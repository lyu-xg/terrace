"""Thread navigation, approvals, and worker handoffs."""

from __future__ import annotations

import asyncio
import base64
import json
import os
import socket
import sqlite3
from http.client import HTTPConnection
import time
from contextlib import closing
from pathlib import Path
from urllib.parse import urlsplit

from tests import go_chrome_harness


class GoChromeThreadsAndHandoffsTest(go_chrome_harness.GoChromeTest):
    def channel_request(self, method, path, body=None):
        socket_path = str(self.root / "channel.sock")

        class ChannelConnection(HTTPConnection):
            def connect(self):
                self.sock = socket.socket(socket.AF_UNIX)
                self.sock.settimeout(5)
                self.sock.connect(socket_path)

        with closing(ChannelConnection("localhost", timeout=5)) as conn:
            conn.request(method, path, json.dumps(body) if body is not None else None,
                         {"Authorization": "Bearer test-adapter", "Content-Type": "application/json"})
            response = conn.getresponse()
            return response.status, response.read()

    async def open_plan(self, project, *, mobile=False):
        pid, tid = project["project"]["id"], project["coordinator"]["id"]
        await self.open(390 if mobile else 1440, 844 if mobile else 900, mobile=mobile, thread=tid)
        await self.choose_theme("light" if mobile else "dark", via_js=True)
        if mobile:
            await self.cdp.eval_js("document.getElementById('btn-lang').click()")
            await self.open_phone_sidebar()
        await self.open_project_page_popup(pid, touch=mobile)
        await self.click("#pp-tab-btn-channels", touch=mobile)
        await self.click("#channel-plan > summary", touch=mobile)

    async def check_plan_import(self, mobile):
        project = self.new_project("运营协作" if mobile else "Channel operations")
        pid = project["project"]["id"]
        path = f"/api/projects/{pid}/channel-bindings"
        target = self.api(f"/api/projects/{pid}/coordinators", "POST", {"title": "客户服务" if mobile else "Customer support"})["thread"]
        self.seed_unread_transcript(target["id"], [("fixture-history", "user", "Earlier conversation", [])])
        room = {"id": "chat_support", "title": "售后讨论组" if mobile else "Support desk", "kind": "group"}
        unplanned = {"id": "chat_events", "title": "活动" if mobile else "Events", "kind": "group"}
        for chat in (room, unplanned):
            status, body = self.channel_request("POST", "/channel/v1/discoveries", chat)
            self.assertEqual(status, 200, body)
        entry = {"adapter_id": "mock", "conversation_id": room["id"], "conversation_kind": "group",
                 "project_id": pid, "thread_id": target["id"], "reset_session": True,
                 "topic_mode": "per_topic", "running_mode": "queue", "owner_ids": ["user_support"]}
        bindings = [entry]
        if not mobile:
            bindings.append({"adapter_id": "mock", "conversation_id": "chat_returns", "conversation_kind": "direct",
                             "project_id": pid, "running_mode": "steer"})
        text = json.dumps({"bindings": bindings}, indent=2)
        await self.open_plan(project, mobile=mobile)
        if mobile:
            plan_file = self.root / "bindings.json"
            plan_file.write_text(text)
            doc = await self.cdp.send("DOM.getDocument")
            node = await self.cdp.send("DOM.querySelector", {"nodeId": doc["root"]["nodeId"], "selector": "#plan-file"})
            await self.cdp.send("DOM.setFileInputFiles", {"nodeId": node["nodeId"], "files": [str(plan_file)]})
            await self.wait("q('#plan-text').value.includes('chat_support')")
        else:
            await self.fill("#plan-text", text)
        await self.click("#plan-preview", touch=mobile)
        await self.visible("#plan-confirm")
        await self.wait("q('#plan-apply').disabled && q('#plan-results .plan-reset') && q('#plan-discoveries').textContent.includes('chat_events')")
        self.assertEqual(self.api(path)["bindings"], [])
        await self.click("#plan-ack", touch=mobile)
        await self.wait("!q('#plan-apply').disabled")
        await self.click("#plan-editor > summary", touch=mobile)
        await self.fill("#plan-text", text + " ")
        await self.wait("q('#plan-apply').disabled && !q('#plan-ack').checked && !q('#plan-results tr')")
        await self.click("#plan-preview", touch=mobile)
        await self.visible("#plan-confirm")
        await self.click("#plan-ack", touch=mobile)
        await self.wait("!q('#plan-apply').disabled")

        for stage in ("preview", "result"):
            if stage == "result":
                await self.click("#plan-apply", touch=mobile)
                await self.wait("q('#plan-results tr[data-status=created]') && q('#pp-channel-bindings code')?.textContent === 'chat_support'")
                await self.wait("q('#plan-apply').disabled")
            await self.cdp.eval_js("document.querySelector('#plan-message').scrollIntoView({block: 'nearest'})")
            self.assertTrue(await self.cdp.eval_js("""(() => {
                const cell = document.querySelector('#plan-results tr[data-status] td:last-child');
                const rect = cell.getBoundingClientRect();
                return rect.width > 0 && rect.left >= 0 && rect.right <= innerWidth &&
                    document.documentElement.scrollWidth <= innerWidth;
            })()"""))
            if out := os.environ.get("TERRACE_CAPTURE_PLAN_SCREENSHOTS"):
                dest = Path(out)
                dest.mkdir(parents=True, exist_ok=True)
                shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
                name = "mobile-light" if mobile else "desktop-dark"
                (dest / f"{name}-{stage}.png").write_bytes(base64.b64decode(shot["data"]))
        applied = self.api(path)["bindings"]
        self.assertEqual([b["conversation_id"] for b in applied], [b["conversation_id"] for b in bindings])
        await self.click("#plan-disable-created", touch=mobile)
        await self.visible("#binding-disable-dialog[open]")
        confirmation = await self.cdp.eval_js("document.querySelector('#disable-targets').textContent")
        for b in applied:
            self.assertIn(b["id"], confirmation)
        await self.click("#disable-confirm", touch=mobile)
        await self.wait("!q('#plan-disable-created').checkVisibility() && q('#plan-rollback-message').textContent")
        status, body = self.channel_request("GET", "/channel/v1/bindings")
        self.assertEqual(status, 200, body)
        self.assertEqual(json.loads(body)["bindings"], [])
        self.assertTrue(all(b["disabled_at"] for b in self.api(path)["bindings"]))

    async def test_channel_plan_desktop(self):
        await self.check_plan_import(False)

    async def test_channel_plan_mobile(self):
        await self.check_plan_import(True)

    async def test_channel_plan_without_discoveries(self):
        first = self.new_project("Registry imports")
        other = self.new_project("Registry support")
        self.assertFalse((self.root / "channel.sock").exists())
        entries = []
        titles = ("Orders desk", "Support desk")
        for (project, chat), title in zip(((first, "registry_orders"), (other, "registry_support")), titles):
            pid = project["project"]["id"]
            inventory = self.api(f"/api/projects/{pid}/channel-bindings")
            self.assertEqual(inventory["discoveries"], [])
            self.assertEqual(inventory["bindings"], [])
            target = self.api(f"/api/projects/{pid}/coordinators", "POST", {"title": title})["thread"]
            entries.append({"project_id": pid, "thread_id": target["id"], "conversation_id": chat,
                            "adapter_id": "registry", "conversation_kind": "group"})
        await self.open_plan(first)
        await self.fill("#plan-text", json.dumps({"bindings": entries}))
        await self.click("#plan-preview")
        await self.wait("!q('#plan-apply').disabled")
        seen_note = "Not seen yet — title will appear after the first message"
        rows = await self.cdp.eval_js("Array.from(document.querySelectorAll('#plan-results tbody tr'), r => r.innerText)")
        self.assertEqual(len(rows), len(entries))
        for row, entry in zip(rows, entries):
            self.assertIn(entry["conversation_id"], row)
            self.assertIn(seen_note, row)
        await self.click("#plan-apply")
        await self.wait("q('#plan-message').textContent === 'Plan applied' && q('#pp-channel-bindings code')?.textContent === 'registry_orders'")
        for entry in entries:
            inventory = self.api(f"/api/projects/{entry['project_id']}/channel-bindings")
            self.assertEqual(inventory["discoveries"], [])
            self.assertEqual([b["conversation_id"] for b in inventory["bindings"]], [entry["conversation_id"]])
            self.assertFalse(inventory["bindings"][0].get("conversation_title"))
        report = await self.cdp.eval_js("document.querySelector('#plan-results').textContent")
        listing = await self.cdp.eval_js("document.querySelector('#pp-channel-bindings').textContent")
        for entry, title in zip(entries, titles):
            bid = self.api(f"/api/projects/{entry['project_id']}/channel-bindings")["bindings"][0]["id"]
            for text in (report, listing):
                self.assertIn(title, text)
                self.assertIn(bid, text)
        # Reopen after a reload: the adapter action operates without the apply report.
        await self.open_plan(first)
        await self.cdp.eval_js("""(() => { const s = document.querySelector('#binding-adapter');
          s.value = 'registry'; s.dispatchEvent(new Event('change')); })()""")
        await self.click("#disable-adapter")
        await self.visible("#binding-disable-dialog[open]")
        content = await self.cdp.eval_js("document.querySelector('#disable-targets').textContent")
        for name in (*titles, "Registry imports", "Registry support"):
            self.assertIn(name, content)
        await self.click("#disable-confirm")
        await self.wait("q('#binding-feedback').textContent.includes('Disabled 2 of 2')")
        self.assertTrue(all(b["disabled_at"] for b in self.api(f"/api/projects/{first['project']['id']}/channel-bindings?scope=all")["bindings"]))

    async def test_channel_plan_reset_scope(self):
        project = self.new_project("Reset checks")
        pid = project["project"]["id"]
        path = f"/api/projects/{pid}/channel-bindings"
        def entry(room, tid):
            return {"project_id": pid, "thread_id": tid, "adapter_id": "mock", "conversation_id": room,
                    "conversation_kind": "group", "reset_session": True}
        empty = self.api(f"/api/projects/{pid}/coordinators", "POST", {"title": "New desk"})["thread"]["id"]
        keep = entry("existing", project["coordinator"]["id"])
        keep_id = self.api(path, "POST", keep)["binding"]["id"]
        self.seed_unread_transcript(keep["thread_id"], [("keep-transcript", "user", "Earlier message", [])])
        await self.open_plan(project)
        await self.fill("#plan-text", json.dumps({"bindings": [keep, entry("new", empty)]}))
        await self.click("#plan-preview")
        await self.wait("!q('#plan-apply').disabled && !q('#plan-confirm').checkVisibility() && !q('.plan-reset')")
        # History appears after preview. The browser may not authorize a new reset silently.
        self.seed_unread_transcript(empty, [("fresh-history", "user", "After the preview", [])])
        self.expected_errors[(409, "/api/channel-bindings/apply")] += 1
        await self.click("#plan-apply")
        await self.wait("q('#plan-message').textContent.includes('Nothing was applied')")
        self.assertEqual([b["id"] for b in self.api(path)["bindings"]], [keep_id])
        await self.click("#plan-editor > summary")
        await self.click("#plan-preview")
        await self.visible("#plan-confirm")
        await self.wait("q('#plan-apply').disabled && q('tr[data-status=would_create] .plan-reset') && !q('tr[data-status=unchanged] .plan-reset')")
        await self.click("#plan-ack")
        await self.click("#plan-apply")
        await self.click("#plan-disable-created")
        await self.visible("#binding-disable-dialog[open]")
        targets = await self.cdp.eval_js("Array.from(document.querySelectorAll('#disable-targets code'), n => n.textContent)")
        self.assertEqual(len(targets), 1)
        self.assertNotIn(keep_id, targets)
        await self.click("#disable-confirm")
        await self.wait("q('#plan-rollback-message').textContent.includes('Disabled 1 of 1')")
        status, body = self.channel_request("GET", "/channel/v1/bindings")
        self.assertEqual(status, 200, body)
        self.assertEqual([b["id"] for b in json.loads(body)["bindings"]], [keep_id])

    async def test_channel_single_disable(self):
        project = self.new_project("Single disable")
        pid = project["project"]["id"]
        path = f"/api/projects/{pid}/channel-bindings"
        bid = self.api(path, "POST", {"adapter_id": "mock", "conversation_id": "single", "conversation_kind": "group",
                                      "thread_id": project["coordinator"]["id"]})["binding"]["id"]
        await self.open(thread=project["coordinator"]["id"])
        await self.open_project_page_popup(pid)
        await self.click("#pp-tab-btn-channels")
        button = f'[data-disable-id="{bid}"]'
        await self.click(button)
        await self.visible("#binding-disable-dialog[open]")
        await self.click("#disable-cancel")
        self.assertFalse(self.api(path)["bindings"][0].get("disabled_at"))
        await self.click(button)
        # A successful DELETE is still authoritative if the following inventory read fails.
        await self.cdp.eval_js("""(() => {
            const fetch = window.fetch;
            window.fetch = (url, opts) => {
                if (String(url).endsWith('/channel-bindings?scope=all')) {
                    window.fetch = fetch;
                    return Promise.resolve(new Response('{}', {status: 503}));
                }
                return fetch(url, opts);
            };
        })()""")
        await self.click("#disable-confirm")
        await self.wait("q('#pp-channel-bindings').textContent.includes('Disabled') && !q('[data-disable-id]') && q('#disable-adapter').disabled")
        await self.click("#pp-channels-refresh")
        await self.wait("q('#pp-channel-bindings').textContent.includes('Disabled · ')")
        self.assertTrue(self.api(path)["bindings"][0]["disabled_at"])
        status, body = self.channel_request("GET", "/channel/v1/bindings")
        self.assertEqual(status, 200, body)
        self.assertEqual(json.loads(body)["bindings"], [])

    async def test_channel_plan_middle_conflict(self):
        project = self.new_project("Atomic import")
        pid = project["project"]["id"]
        path = f"/api/projects/{pid}/channel-bindings"
        entries = []
        for chat in ("first", "middle", "last"):
            target = self.api(f"/api/projects/{pid}/coordinators", "POST", {"title": chat})["thread"]
            entries.append({"adapter_id": "mock", "conversation_id": chat, "conversation_kind": "direct",
                            "project_id": pid, "thread_id": target["id"]})
        await self.open_plan(project)
        await self.fill("#plan-text", json.dumps({"bindings": entries}))
        await self.click("#plan-preview")
        await self.wait("!q('#plan-apply').disabled")
        # A different operator claims the middle target after the preview.
        self.api(path, "POST", {**entries[1], "conversation_id": "another-chat"})
        self.expected_errors[(409, "/api/channel-bindings/apply")] += 1
        await self.click("#plan-apply")
        await self.wait("q('#plan-message').textContent.includes('Nothing was applied')")
        rows = await self.cdp.eval_js("Array.from(document.querySelectorAll('#plan-results tbody tr'), r => r.dataset.status)")
        self.assertEqual(rows, ["not_applied", "conflict", "not_applied"])
        await self.wait("q('#pp-channel-bindings code')?.textContent === 'another-chat'")
        self.assertEqual([b["conversation_id"] for b in self.api(path)["bindings"]], ["another-chat"])
        await self.wait("q('#plan-apply').disabled")


    async def test_channel_discovery_binding(self):
        for device, width, height in [("desktop", 1440, 900), ("mobile", 390, 844)]:
            mobile = device == "mobile"
            for lang in ("en", "zh"):
                with self.subTest(device=device, lang=lang):
                    project = self.new_project(f"Release {device} {lang}")
                    pid, tid = project["project"]["id"], project["coordinator"]["id"]
                    target = self.api(f"/api/projects/{pid}/coordinators", "POST", {"title": "发布协调" if lang == "zh" else "Release planning"})["thread"]
                    await self.open(width, height, mobile=mobile, thread=tid)
                    if lang == "zh":
                        await self.cdp.eval_js("document.getElementById('btn-lang').click()")
                    if mobile:
                        await self.open_phone_sidebar()
                    await self.open_project_page_popup(pid, touch=mobile)
                    await self.click("#pp-tab-btn-channels", touch=mobile)
                    empty = "近期没有发现未绑定的会话。" if lang == "zh" else "No unbound conversations seen recently."
                    await self.wait(f"q('#pp-channel-discoveries').textContent === {json.dumps(empty)}")
                    room = {"id": f"oc_0156789abcdef0123456789abcdef012_{device}_{lang}",
                            "kind": "group"}
                    if not mobile:
                        room["title"] = "发布讨论组" if lang == "zh" else "Release discussion"
                    status, body = self.channel_request("POST", "/channel/v1/discoveries", room)
                    self.assertEqual(status, 200, body)
                    await self.click("#pp-channels-refresh", touch=mobile)
                    button = "#pp-channel-discoveries button"
                    await self.visible(button)
                    await self.wait(f"q('#pp-channel-discoveries code')?.textContent === {json.dumps(room['id'])}")
                    label = "绑定到协调者" if lang == "zh" else "Bind to Coordinator"
                    await self.wait(f"q('{button}').textContent === {json.dumps(label)}")
                    await self.cdp.eval_js(f"document.querySelector('#pp-channel-coordinator').value = {json.dumps(target['id'])}")
                    title = "发布与验收 <工作组>" if lang == "zh" else "Release & QA <Working Group>"
                    for step, selector in [("discover", button), ("bound", "#pp-channel-bindings > .channel-row:first-child strong")]:
                        if step == "bound":
                            await self.click(button, touch=mobile)
                            await self.wait(f"q('#pp-channel-bound code')?.textContent === {json.dumps(room['id'])}")
                            await self.wait(f"q('#pp-channel-discoveries').textContent === {json.dumps(empty)}")
                            self.assertEqual(await self.cdp.eval_js("document.querySelector('#pp-channel-bindings > .channel-row:first-child strong')?.textContent || ''"),
                                             room.get("title", ""))
                            event = {"event_id": "batch", "message_ids": ["msg"], "reply_to_id": "msg",
                                     "conversation": {**room, "title": title},
                                     "sender": {"id": "member", "name": "Alex"}, "text": "Ready for review?"}
                            status, body = self.channel_request("POST", "/channel/v1/events", event)
                            self.assertEqual(status, 200, body)
                            self.assertEqual(json.loads(body)["status"], "accepted")
                            await self.click("#pp-channels-refresh", touch=mobile)
                            await self.wait(f"q('{selector}')?.textContent === {json.dumps(title)}")
                        self.assertTrue(await self.cdp.eval_js(f"""(() => {{
                            const node = document.querySelector('{selector}'), r = node.getBoundingClientRect();
                            return node.checkVisibility() && r.width > 0 && r.left >= 0 && r.right <= innerWidth &&
                                r.top >= 0 && r.bottom <= innerHeight && document.documentElement.scrollWidth <= innerWidth;
                        }})()"""))
                        if out := os.environ.get("TERRACE_CAPTURE_DISCOVERY_SCREENSHOTS"):
                            path = Path(out)
                            path.mkdir(parents=True, exist_ok=True)
                            await self.cdp.eval_js("""Promise.all(document.getAnimations().filter(
                                a => Number.isFinite(a.effect?.getComputedTiming().endTime)
                            ).map(a => a.finished.catch(() => {})))""")
                            await self.cdp.eval_js("new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))")
                            shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
                            (path / f"{device}-{lang}-{step}.png").write_bytes(base64.b64decode(shot["data"]))
                    listing = self.api(f"/api/projects/{pid}/channel-bindings")
                    self.assertEqual(listing["discoveries"], [])
                    self.assertEqual([(b["thread_id"], b["conversation_id"], b["conversation_title"]) for b in listing["bindings"]],
                                     [(target["id"], room["id"], title)])
                    await self.close_project_page_popup(touch=mobile)

    async def test_channel_conversation_view(self):
        plain = self.new_project("Notebook")["coordinator"]["id"]
        project = self.new_project("Studio")
        pid = project["project"]["id"]
        tid = self.api(f"/api/projects/{pid}/coordinators", "POST", {"title": "Print workshop"})["thread"]["id"]
        self.api(f"/api/projects/{pid}/channel-bindings", "POST", {
            "adapter_id": "mock", "conversation_id": "room", "conversation_kind": "group", "thread_id": tid,
        })
        self.seed_unread_transcript(tid, [
            ("question", "user", "When does the print workshop start?", []),
            ("admin", "user", "Check the studio calendar first.", []),
            ("legacy", "assistant", "We start at **10:00** on Saturday. Materials are included.",
             [{"name": "calendar", "status": "done", "parameters": {}}]),
            ("private", "assistant", "Calendar verified. Studioledger updated.", []),
            ("quiet", "assistant", "No follow-up needed.", []),
            ("recorded", "channel_outbound", "Doors open at 9:45. Please use the courtyard entrance.", []),
        ])
        origins = {
            "question": {"source": {"conversation": {"id": "room", "title": "Print club"},
                                    "sender": {"name": "Alex", "role": "member"}}},
            "legacy": {"outbound": {"mode": "reply", "delivery_status": "sent"}},
            "quiet": {"outbound": {"mode": "silent", "delivery_status": "suppressed"}},
            "recorded": {"outbound": {"mode": "mirrored", "delivery_status": "recorded"}},
        }
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.executemany("UPDATE messages SET channel_origin_json=?, author_label=? WHERE id=?",
                           [(json.dumps(origin), "Alex" if key == "question" else "Studio", key)
                            for key, origin in origins.items()])
            db.execute("UPDATE messages SET reply_to_json=? WHERE id='recorded'",
                       (json.dumps({"message_id": "admin", "excerpt": "Check the studio calendar first."}),))
            db.execute("UPDATE threads SET last_read_message_id='recorded', unread_count=0, read_watermark_set=1 WHERE id=?", (tid,))
        await self.open(1280, 900, thread=plain)
        await self.wait("q('#channel-view') && !q('#channel-view').checkVisibility()")
        await self.cdp.eval_js(f"location.hash = '#thread/{tid}'")
        all_rows = "Array.from(document.querySelectorAll('#message-list [data-msg-id]'), el => el.dataset.msgId).join(',')"
        full = f"{all_rows} === 'question,admin,legacy,private,quiet,recorded' && q('[data-msg-id=legacy] .activity-fold')"
        filtered = f"{all_rows} === 'question,legacy,recorded' && !q('#message-list .activity-fold')"
        await self.wait(full)
        await self.click("#channel-view button:last-child")
        await self.wait(filtered)
        await self.click("[data-msg-id=recorded] .msg-reply-quote")
        await self.wait("q('[data-msg-id=admin].reply-jump-flash') && q('#channel-view button:first-child[aria-pressed=true]')")
        await self.wait(full)
        await self.click("#channel-view button:last-child")
        await self.wait(filtered)
        await self.click("#btn-mode-chat")
        await self.wait("location.hash.startsWith('#chat') && !q('#channel-view').checkVisibility()")
        await self.click("#btn-mode-projects")
        await self.wait(filtered)
        # Repeat while the first search highlight would still be active.
        for attempt in range(2):
            if attempt:
                await self.click("#channel-view button:last-child")
                await self.wait(filtered)
            await self.press("k", 75, modifiers=2)
            await self.fill("#quickjump-input", "Studioledger")
            await self.click("#quickjump-messages [data-message-id=private]")
            await self.wait("q('[data-msg-id=private].message-search-highlight') && q('#channel-view button:first-child[aria-pressed=true]')")
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.click("#channel-view button:last-child", touch=True)
        await self.wait(filtered)
        await self.wait("q('#btn-resolve-thread').checkVisibility()")
        self.assertTrue(await self.cdp.eval_js("""(() => {
            const header = document.querySelector('#channel-view').closest('header');
            return header.scrollWidth <= header.clientWidth && header.querySelector('.chat-title-group').clientWidth > 75;
        })()"""))
        await self.click("#btn-header-more", touch=True)
        await self.wait("q('#btn-menu-open-file').checkVisibility()")

    async def test_channel_view_attention_jump(self):
        (self.root / "choice-mode").touch()
        project = self.new_project("Report format")
        pid, tid = project["project"]["id"], project["coordinator"]["id"]
        self.api(f"/api/projects/{pid}/channel-bindings", "POST", {
            "adapter_id": "mock", "conversation_id": "room", "conversation_kind": "group", "thread_id": tid,
        })
        await self.open(thread=tid)
        self.api(f"/api/threads/{tid}/messages", "POST", {"content": "Plan the report"})
        await self.wait("q('.msg-wrap:not(.is-streaming) .choice-option') && !q('#btn-stop').checkVisibility()")
        await self.click("#channel-view button:last-child")
        await self.wait("!q('.choice-option') && q('#attention-jump').checkVisibility()")
        await self.click("#attention-jump")
        await self.wait("q('#channel-view button:first-child[aria-pressed=true]') && "
                        "q('.choice-card .choice-option:focus')?.checkVisibility()")
        self.assertFalse(await self.cdp.eval_js("!!document.querySelector('#toast-container .toast')"))

    async def test_channel_view_empty_history_and_updates(self):
        project = self.new_project("Workshop")
        pid, tid = project["project"]["id"], project["coordinator"]["id"]
        self.api(f"/api/projects/{pid}/channel-bindings", "POST", {
            "adapter_id": "mock", "conversation_id": "room", "conversation_kind": "group", "thread_id": tid,
        })
        self.seed_unread_transcript(tid, [("early", "channel_outbound", "Registration opened.", [])] + [
            (f"internal_{i}", "user", f"Check item {i}.", []) for i in range(45)
        ])
        await self.open(thread=tid)
        await self.wait("q('[data-msg-id=internal_44]')")
        await self.click("#channel-view button:last-child")
        await self.wait("q('#message-list').innerText.includes('No channel conversations') && q('#btn-load-earlier').checkVisibility()")
        await self.click("#message-list button")
        await self.wait("q('[data-msg-id=internal_44]')")
        await self.click("#channel-view button:last-child")
        await self.click("#btn-load-earlier")
        await self.wait("q('[data-msg-id=early]') && !q('[data-msg-id=internal_44]')")
        status, body = self.channel_request("POST", "/channel/v1/outbound/send", {
            "thread_id": tid, "content": "Two places remain.", "source_label": "Studio",
            "content_kind": "markdown", "idempotency_key": "places"})
        self.assertEqual(status, 200, body)
        await self.wait("q('.role-channel_outbound [data-status=pending]')")
        status, body = self.channel_request("GET", "/channel/v1/outbox?wait=3")
        self.assertEqual(status, 200)
        item, = json.loads(body)["items"]
        status, _ = self.channel_request("POST", f"/channel/v1/outbox/{item['id']}/ack", {
            "lease_id": item["lease_id"], "status": "sent", "platform_message_ids": ["places"]})
        self.assertEqual(status, 200)
        await self.wait("q('.role-channel_outbound [data-status=sent]') && !q('#message-list .role-user')")
        self.set_reply("Yes, registration is open.", stream=True)
        status, _ = self.channel_request("POST", "/channel/v1/events", {
            "event_id": "ask", "message_ids": ["ask"], "reply_to_id": "ask",
            "conversation": {"id": "room", "kind": "group", "title": "Print club"},
            "sender": {"id": "guest", "name": "Alex", "tenant": "internal"}, "text": "Can I still register?"})
        self.assertEqual(status, 200)
        await self.wait("q('.role-user .msg-channel-source') && q('.role-assistant [data-status=pending]') && !q('#message-list .activity-fold')")

    async def test_channel_outbound(self):
        project = self.new_project("Release desk")
        pid, tid = project["project"]["id"], project["coordinator"]["id"]
        self.api(f"/api/projects/{pid}/channel-bindings", "POST", {
            "adapter_id": "mock", "conversation_id": "room", "conversation_kind": "group", "thread_id": tid,
        })

        def adapter(path, data=None):
            status, body = self.channel_request("GET" if data is None else "POST", "/channel/v1/" + path, data)
            self.assertEqual(status, 200, body)
            return json.loads(body)

        def inbound(key, text):
            adapter("events", {"event_id": key, "message_ids": [key], "reply_to_id": key,
                               "conversation": {"id": "room", "kind": "group", "title": "Release room"},
                               "sender": {"id": "member", "name": "Release lead", "tenant": "internal"}, "text": text})

        def delivered(key):
            items = adapter("outbox?wait=3")["items"]
            self.assertEqual(len(items), 1)
            item = items[0]
            adapter(f"outbox/{item['id']}/ack", {"lease_id": item["lease_id"], "status": "sent",
                                                 "platform_message_ids": [key]})

        await self.open(1180, 940, thread=tid)
        self.set_reply("All checks passed. The release is ready for review.", stream=True)
        inbound("check", "How did the release checks go?")
        await self.wait("q('.role-assistant .msg-channel-delivery')?.textContent === 'Sending…'")
        delivered("answer")
        await self.wait("q('.role-assistant .msg-channel-delivery')?.textContent === 'Sent to channel'")
        (self.root / "channel-silent").touch()
        self.set_reply("No follow-up needed.", hold=True, stream=True)
        inbound("thanks", "Thanks, I can take it from here.")
        await self.wait("q('.role-assistant.is-streaming')?.textContent.includes('No follow-up needed.')")
        mirrored = {"conversation_id": "room", "platform_message_id": "preview", "content_kind": "card",
                    "source_label": "Preview bot", "content": "**Preview published** · Build 128 is available."}
        adapter("outbound/record", mirrored)
        await self.wait("q('.role-channel_outbound .msg-channel-delivery')?.textContent === 'Sent externally'")
        self.assertTrue(await self.cdp.eval_js("!!document.querySelector('.role-assistant.is-streaming')"))
        (self.root / "release").touch()
        await self.wait("q('.is-channel-silent .msg-channel-delivery')?.textContent === 'Silent · not sent to channel'")
        sent = self.api("/api/channels/outbound/send", "POST", {
            "thread_id": tid, "content": "Review opens at **14:00 UTC**.", "source_label": "Release desk",
            "content_kind": "markdown", "idempotency_key": "review"})
        self.assertEqual(sent["status"], "queued")
        await self.wait("q('.role-channel_outbound [data-status=pending]')")
        delivered("review")
        await self.wait("q('.role-channel_outbound [data-status=sent]')")
        echo = adapter("outbound/record", dict(mirrored, platform_message_id="review"))
        self.assertEqual(echo["message_id"], sent["message_id"])
        self.assertEqual(echo["status"], "duplicate")
        await self.wait("q('.role-channel_outbound strong') && q('.role-channel_outbound .block-reply-btn')")
        for theme in ("light", "dark"):
            await self.choose_theme(theme, via_js=True)
            await self.wait("document.querySelectorAll('.role-channel_outbound').length === 2")
            if out := os.environ.get("TERRACE_CAPTURE_CHANNEL_SCREENSHOTS"):
                path = Path(out)
                path.mkdir(parents=True, exist_ok=True)
                await self.cdp.eval_js("document.fonts.ready")
                clip = await self.cdp.eval_js("""(() => {
                    const rows = [...document.querySelectorAll('#message-list .msg-wrap')];
                    const first = rows[0].getBoundingClientRect(), last = rows.at(-1).getBoundingClientRect();
                    return {x: first.x - 18, y: first.y - 18, width: first.width + 36,
                            height: last.bottom - first.y + 36, scale: 1};
                })()""")
                self.assertGreaterEqual(clip["y"], 0)
                shot = await self.cdp.send("Page.captureScreenshot", {"format": "png", "clip": clip})
                (path / f"outbound-{theme}.png").write_bytes(base64.b64decode(shot["data"]))
        await self.cdp.eval_js("document.querySelector('.role-channel_outbound .block-reply-btn').click()")
        await self.wait("q('.composer-reply-excerpt')?.textContent.includes('Preview published')")
        await self.cdp.eval_js("document.querySelector('.composer-reply-cancel').click()")
        self.api("/api/channels/outbound/send", "POST", {"thread_id": tid, "content": "Retry later"})
        item = adapter("outbox?wait=3")["items"][0]
        adapter(f"outbox/{item['id']}/ack", {"lease_id": item["lease_id"], "status": "failed"})
        await self.wait("q('.role-channel_outbound [data-status=dead]')?.textContent === 'Delivery failed'")
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.cdp.eval_js("document.getElementById('btn-lang').click()")
        await self.wait("q('.is-channel-silent .msg-channel-delivery')?.textContent === '静默 · 未发送至通道'")
        self.assertTrue(await self.cdp.eval_js("document.documentElement.scrollWidth <= innerWidth"))

    async def test_channel_source_marker(self):
        project = self.new_project("Release")
        pid, tid = project["project"]["id"], project["coordinator"]["id"]
        self.api(f"/api/projects/{pid}/channel-bindings", "POST", {
            "adapter_id": "mock", "conversation_id": "room", "conversation_kind": "group", "thread_id": tid,
        })
        self.set_reply("The build passed.")
        event = {"event_id": "batch", "message_ids": ["msg"], "reply_to_id": "msg",
                 "conversation": {"id": "room", "kind": "group", "title": "Release room"},
                 "sender": {"id": "user", "name": "Alex", "tenant": "internal"}, "text": "Did the build pass?"}
        self.assertEqual(self.channel_request("GET", "/api/meta")[0], 404)
        status, body = self.channel_request("POST", "/channel/v1/events", event)
        self.assertEqual(status, 200, body)
        self.assertEqual(json.loads(body)["status"], "accepted")
        await self.open(thread=tid)
        await self.wait("q('#message-list').innerText.includes('The build passed.')")
        for device, width, height in [("desktop", 1440, 900), ("mobile", 390, 844)]:
            await self.cdp.set_viewport(width, height, mobile=device == "mobile")
            for lang, label in [("en", "Channel · Release room · Member"), ("zh", "通道 · Release room · 成员")]:
                await self.cdp.eval_js(f"""if (document.documentElement.lang !== '{'zh-CN' if lang == 'zh' else 'en'}')
                    document.getElementById('btn-lang').click()""")
                await self.wait(f"q('.msg-channel-source')?.textContent === {json.dumps(label)}")
                self.assertTrue(await self.cdp.eval_js("""(() => {
                    const el = document.querySelector('.msg-channel-source'), r = el.getBoundingClientRect();
                    return el.checkVisibility() && r.width > 0 && r.left >= 0 && r.right <= innerWidth
                        && r.top >= 0 && r.bottom <= innerHeight && document.documentElement.scrollWidth <= innerWidth;
                })()"""))
                if out := os.environ.get("TERRACE_CAPTURE_CHANNEL_SCREENSHOTS"):
                    path = Path(out)
                    path.mkdir(parents=True, exist_ok=True)
                    shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
                    (path / f"{device}-{lang}.png").write_bytes(base64.b64decode(shot["data"]))

    async def test_coordinator_handle_editor(self):
        capture_dir = os.environ.get("TERRACE_CAPTURE_HANDLE_SCREENSHOTS")
        for device, width, height in (("desktop", 1440, 900), ("mobile", 390, 844)):
            mobile = device == "mobile"
            for theme, lang in (("light", "en"), ("dark", "zh-CN")):
                with self.subTest(device=device, theme=theme):
                    project = self.new_project(f"Release {device} {theme}")
                    pid = project["project"]["id"]
                    primary = project["coordinator"]["id"]
                    peer = self.api(f"/api/projects/{pid}/coordinators", "POST", {"title": "Release planning"})["thread"]
                    await self.open(width, height, mobile=mobile, thread=primary)
                    await self.choose_theme(theme, touch=mobile, via_js=mobile)

                    for thread_id, old_handle in ((primary, "coordinator"), (peer["id"], "release-planning")):
                        await self.open(width, height, mobile=mobile, thread=thread_id)
                        if lang == "zh-CN":
                            await self.cdp.eval_js("document.getElementById('btn-lang').click()")
                        await self.wait(f"document.documentElement.lang === '{lang}' && document.documentElement.dataset.theme === '{theme}'")
                        await self.click("#btn-header-more", touch=mobile)
                        await self.click("#btn-edit-handle", touch=mobile)
                        await self.wait(f"q('#thread-title-input').value === '{old_handle}'")
                        await self.wait("document.activeElement.id === 'thread-title-input'")
                        self.assertEqual(await self.cdp.eval_js("document.querySelector('#thread-title-heading').textContent"),
                                         "Edit handle and charter" if lang == "en" else "编辑寻址名和职责")
                        if thread_id == primary:
                            await self.fill("#thread-title-input", "   ")
                            await self.click("#thread-title-submit", touch=mobile)
                            await self.wait("q('#thread-title-input').validity.valueMissing && q('#thread-title-input').checkVisibility()")
                        handle = "release-desk" if thread_id == primary else "release-review"
                        await self.fill("#thread-title-input", handle)
                        charter = "Coordinate release timing and sign-off." if lang == "en" else "协调发布排期和上线确认。"
                        await self.fill("#thread-charter-input", charter)
                        self.assertTrue(await self.cdp.eval_js("""(() => {
                            const r = document.querySelector('#thread-charter-input').getBoundingClientRect();
                            return r.width > 0 && r.left >= 0 && r.right <= innerWidth && r.bottom <= innerHeight;
                        })()"""))
                        if capture_dir and thread_id == primary:
                            await self.wait("!q('#toast-container .toast')")
                            await self.cdp.eval_js("""Promise.all(document.getAnimations()
                                .filter(a => Number.isFinite(a.effect?.getComputedTiming().endTime))
                                .map(a => a.finished.catch(() => {})))""")
                            shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
                            dest = Path(capture_dir)
                            dest.mkdir(parents=True, exist_ok=True)
                            (dest / f"{device}-{theme}.png").write_bytes(base64.b64decode(shot["data"]))
                        await self.click("#thread-title-submit", touch=mobile)
                        await self.wait("q('#modal-thread-title').classList.contains('hidden')")
                        saved = self.api(f"/api/threads/{thread_id}")["thread"]
                        self.assertEqual((saved["handle"], saved["charter"]), (handle, charter))
                        await self.click("#btn-header-more", touch=mobile)
                        await self.click("#btn-edit-handle", touch=mobile)
                        await self.wait(f"q('#thread-charter-input').value === {json.dumps(charter)}")
                        await self.fill("#thread-charter-input", "")
                        await self.click("#thread-title-submit", touch=mobile)
                        await self.wait("q('#modal-thread-title').classList.contains('hidden')")
                        self.assertFalse(self.api(f"/api/threads/{thread_id}")["thread"].get("charter"))

    async def test_fork_coordinator_from_header_and_message(self):
        project = self.new_project("Planning")
        primary = project["coordinator"]["id"]
        with closing(sqlite3.connect(self.data / "projects.db")) as database, database:
            database.executemany(
                "INSERT INTO messages (id, thread_id, role, content, created_at) VALUES (?, ?, ?, ?, ?)",
                [(f"msg_plan{i}", primary, role, text, f"2026-01-01T00:00:0{i}Z")
                 for i, (role, text) in enumerate([("user", "Draft plan"), ("assistant", "First draft"),
                                                   ("user", "Revise it")])],
            )

        async def opened(previous, count):
            await self.wait(f"location.hash.startsWith('#thread/') && location.hash !== '#thread/{previous}'")
            peer = (await self.cdp.eval_js("location.hash")).split("/")[-1]
            await self.wait(f"""q('#coordinator-slot [data-thread-id="{peer}"]')?.classList.contains('active')
                && document.querySelectorAll('#coordinator-pane .msg-wrap').length === {count}""")
            await self.wait(f"Array.from(document.querySelectorAll('.toast')).some(t => t.textContent.includes('{count}'))")
            data = self.api(f"/api/threads/{peer}")
            self.assertFalse(data["thread"]["is_default"])
            self.assertEqual(data["thread"]["role"], "coordinator")
            self.assertEqual(len(data["messages"]), count)
            return peer, data["messages"]

        await self.open(thread=primary)
        await self.click("#btn-header-more")
        await self.wait("q('#btn-fork-coordinator')?.textContent === 'Fork coordinator'")
        await self.click("#btn-fork-coordinator")
        full, rows = await opened(primary, 3)
        self.assertEqual([m["content"] for m in rows], ["Draft plan", "First draft", "Revise it"])

        await self.cdp.eval_js("document.getElementById('btn-lang').click()")
        await self.wait("document.documentElement.lang === 'zh-CN'")
        block = f'[data-message-id="{rows[1]["id"]}"] .md-block'
        x, y = await self.point_inside(block)
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": x, "y": y})
        await self.click(block + " .block-more-btn")
        await self.wait("q('.block-more-menu:not(.hidden) .block-more-fork')?.textContent.trim() === '从此处分叉'")
        await self.click(".block-more-fork")
        mid, rows = await opened(full, 2)
        self.assertNotEqual(mid, primary)
        self.assertEqual([m["content"] for m in rows], ["Draft plan", "First draft"])
        self.assertEqual(len(self.api(f"/api/threads/{primary}")["messages"]), 3)

    async def test_peer_coordinator_navigation_and_lifecycle(self):
        (self.root / "coordinator-workers").touch()
        capture_dir = os.environ.get("TERRACE_CAPTURE_COORDINATOR_SCREENSHOTS")

        async def capture(step):
            self.assertTrue(await self.cdp.eval_js("document.documentElement.scrollWidth <= innerWidth"))
            if capture_dir:
                await self.wait("!q('#toast-container .toast')")
                await self.cdp.eval_js("""Promise.all(document.getAnimations()
                    .filter(a => Number.isFinite(a.effect?.getComputedTiming().endTime))
                    .map(a => a.finished.catch(() => {})))""")
                dest = Path(capture_dir)
                dest.mkdir(parents=True, exist_ok=True)
                shot = await self.cdp.send("Page.captureScreenshot", {"format": "png", "optimizeForSpeed": True})
                (dest / f"{device}-{lang}-{step}.png").write_bytes(base64.b64decode(shot["data"]))

        async def sidebar():
            if not mobile:
                return
            if not await self.cdp.eval_js("document.querySelector('#sidebar').classList.contains('open')"):
                await self.click("#btn-toggle-sidebar", touch=True)
            # A tap is delivered by coordinates. Wait for the drawer to stop moving.
            await self.wait("q('#sidebar.open')?.getBoundingClientRect().left >= 0")

        for device, width, height in [("desktop", 1440, 900), ("mobile", 390, 844)]:
            mobile = device == "mobile"
            for lang in ("en", "zh"):
                with self.subTest(device=device, lang=lang):
                    project = self.new_project(f"Release {device} {lang}")
                    pid, primary = project["project"]["id"], project["coordinator"]["id"]
                    other = self.api(f"/api/projects/{pid}/threads", "POST", {
                        "title": "Update release notes", "workspace_mode": "shared", "auto_start": False,
                    })["thread"]["id"]
                    await self.open(width, height, mobile=mobile, thread=primary)
                    await self.wait(f"""q('#coordinator-slot [data-thread-id="{primary}"]')?.classList.contains('active')""")
                    if lang == "zh":
                        await self.cdp.eval_js("document.getElementById('btn-lang').click()")
                    await self.wait(f"document.documentElement.lang === '{'zh-CN' if lang == 'zh' else 'en'}'")
                    await sidebar()
                    await self.click("#btn-new-coordinator", touch=mobile)
                    await self.fill("#thread-title-input", "Release planning")
                    await capture("create")
                    await self.click("#thread-title-submit", touch=mobile)
                    await self.wait("q('#active-thread-title').textContent === 'Release planning' && !q('#worker-pane').checkVisibility()")
                    peer = (await self.cdp.eval_js("location.hash")).split("/")[-1]
                    await sidebar()
                    await self.click(f'#coordinator-slot [data-thread-id="{primary}"]', touch=mobile)
                    if not mobile:
                        await self.wait("q('#worker-active-thread-title').textContent === 'Update release notes'")
                    await sidebar()
                    await self.click(f'#coordinator-slot [data-thread-id="{peer}"]', touch=mobile)
                    await self.wait(f"location.hash === '#thread/{peer}' && !q('#worker-pane').checkVisibility()")
                    await capture("switch")

                    if not mobile:
                        # A stale history pair must not reopen a worker owned by the default Coordinator.
                        await self.cdp.eval_js(f"""history.replaceState(
                            {{...history.state, terraceProjectId: '{pid}', terraceWorkerId: '{other}'}}, '');
                            history.back()""")
                        await self.wait(f"location.hash === '#thread/{primary}' && q('#worker-pane').checkVisibility()")
                        await self.cdp.eval_js("history.forward()")
                        await self.wait(f"location.hash === '#thread/{peer}' && !q('#worker-pane').checkVisibility()")
                        # Freeze summary revalidation so the initial, cached render is observable.
                        await self.wait(f"JSON.parse(localStorage.getItem('terrace_boot_snapshot_v1') || '{{}}').activeThreadId === '{peer}'")
                        gate = await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": f"""
                            const snapKey = "terrace_boot_snapshot_v1";
                            const snap = JSON.parse(localStorage.getItem(snapKey));
                            snap.activeWorkerId = "{other}";
                            localStorage.setItem(snapKey, JSON.stringify(snap));
                            history.replaceState({{...history.state, terraceWorkerId: null}}, "");
                            const original = window.fetch.bind(window);
                            const ready = new Promise(resolve => {{
                                window.releaseSummary = () => {{ window.fetch = original; resolve(); }};
                            }});
                            window.fetch = (url, options) => String(url).includes("/api/projects/{pid}?summary=1")
                                ? ready.then(() => original(url, options)) : original(url, options);
                        """})
                        await self.cdp.reload()
                        await self.wait("window.releaseSummary && q('#active-thread-title')?.textContent === 'Release planning'")
                        self.assertFalse(await self.cdp.eval_js("document.getElementById('worker-pane').checkVisibility()"))
                        await self.cdp.send("Page.removeScriptToEvaluateOnNewDocument", {"identifier": gate["identifier"]})
                        await self.cdp.eval_js("window.releaseSummary()")
                        await self.wait("q('#conn-dot.ok') && !q('#worker-pane').checkVisibility()")
                    await self.click("#btn-header-more", touch=mobile)
                    await self.click("#btn-rename-thread", touch=mobile)
                    await self.fill("#thread-title-input", "Release schedule")
                    await self.click("#thread-title-submit", touch=mobile)
                    await self.wait("q('#active-thread-title').textContent === 'Release schedule' && !q('#modal-thread-title').checkVisibility()")
                    await capture("rename")

                    self.api(f"/api/threads/{peer}/messages", "POST", {"content": "Review the milestones"})
                    await self.wait("q('#worker-list').textContent.includes('Review milestones')")
                    owned = next(t for t in self.api(f"/api/projects/{pid}")["threads"] if t["parent_thread_id"] == peer)
                    await sidebar()
                    await self.click(f'#worker-list [data-thread-id="{owned["id"]}"]', touch=mobile)
                    await self.wait(f"location.hash === '#thread/{owned['id']}'")
                    caption = "Forwarded via Release schedule" if lang == "en" else "由Release schedule转达"
                    await self.wait(f"q('.forwarded-message .forwarded-label')?.textContent === {json.dumps(caption)}")
                    await capture("worker")
                    if mobile:
                        await self.wait("q('#btn-return-coordinator').title.includes('Release schedule')")
                        await self.click("#btn-return-coordinator", touch=True)
                    else:
                        await self.wait("q('#active-thread-title').textContent === 'Release schedule'")
                        await self.click("#btn-close-worker-pane")
                    await self.wait(f"location.hash === '#thread/{peer}' && q('#active-thread-title').textContent === 'Release schedule'")
                    await capture("return")
                    await self.wait("Array.from(document.querySelectorAll('#message-list .role-assistant'))"
                                    ".some(e => e.textContent.includes('Milestone review complete.')) && !q('#btn-stop').checkVisibility()")
                    if not mobile:
                        # Resolving a peer also dismisses its open split.
                        await self.click(f'#worker-list [data-thread-id="{owned["id"]}"]')
                        await self.wait(f"history.state.terraceWorkerId === '{owned['id']}' && q('#worker-pane').checkVisibility()")
                    await self.click("#btn-resolve-thread", touch=mobile)
                    await self.wait(f"location.hash === '#thread/{primary}' && history.state.terraceWorkerId === null && "
                                    "!q('#worker-pane').checkVisibility()")
                    await sidebar()
                    await self.wait(f"""q('#resolved-list [data-thread-id="{peer}"]')?.classList.contains('is-resolved')""")
                    if not await self.cdp.eval_js("document.getElementById('resolved-section').open"):
                        await self.click("#resolved-section > summary", touch=mobile)
                    await capture("resolve")
                    await self.cdp.eval_js("window.confirm = () => true")
                    await self.click(f'#resolved-list [data-thread-id="{peer}"] .thread-del-btn', touch=mobile)
                    await self.wait(f"""location.hash === '#thread/{primary}' && !q('#sidebar [data-thread-id="{peer}"]')""")
                    self.assertIsNone(self.api(f"/api/threads/{owned['id']}")["thread"]["parent_thread_id"])

    def create_channel_bound_peer(self):
        source, target = (self.new_project(name) for name in ("Planning", "Release"))
        a, desk = source["coordinator"]["id"], target["coordinator"]["id"]
        pid = target["project"]["id"]
        peer = self.api(f"/api/projects/{pid}/coordinators", "POST", {"title": "Release notes"})["thread"]["id"]
        self.api(f"/api/projects/{pid}/channel-bindings", "POST", {
            "adapter_id": "mock", "conversation_id": "room", "conversation_kind": "group", "thread_id": peer,
        })
        self.api(f"/api/threads/{peer}", "PATCH", {"handle": "notes"})
        return a, desk, peer

    async def test_local_peer_answer_fold(self):
        _, _, thread = self.create_channel_bound_peer()
        await self.open(thread=thread)
        result = await self.cdp.eval_js("""(async () => {
            const { state, conversationPanes, i18n } = await import('./static/app/state.js');
            const { renderMessageElement, peerDirectionSvg } = await import('./static/app/message-element.js');
            const { approvalsByThread } = await import('./static/app/approvals.js');
            const { choicesByThread } = await import('./static/app/choices.js');
            const pane = conversationPanes.coordinator;
            const thread = pane.activeThreadId;
            const project = state.projects.find(p => p.id !== state.activeProjectId);
            const peer = { kind: "reply", to: "Project A", state: "delivered",
                project_id: project.id, thread_id: "thr_caller", message_id: "receipt" };
            const m = { id: "answer", thread_id: thread, role: "assistant", status: "done",
                author_label: "model", peer, content: "**Friday** ![chart](chart.png)",
                worked_ms: 2400, work_trace: [{ kind: "thinking", text: "Checking" }],
                dispatched_threads: [{ id: "thr_worker", title: "Check" }] };
            const item = { id: "request", thread_id: thread, source_message_id: m.id, status: "pending" };
            choicesByThread.set(thread, new Map([[item.id, { ...item, question: "When?", choice: {options: []} }]]));
            approvalsByThread.set(thread, new Map([[item.id, { ...item, target: "Check" }]]));
            const render = props => renderMessageElement(pane, {...m, ...props}, { threadRole: "coordinator" });
            i18n.setLang("en");
            const wrap = render({});
            const fold = wrap.querySelector(".event-fold.peer-fold");
            const body = fold.querySelector(".peer-body");
            const collapsed = !fold.open && wrap.matches(".is-peer.is-peer-outbound");
            fold.querySelector("summary").click();
            const label = wrap.querySelector(".msg-author").textContent;
            const ordinary = render({peer: null});
            const streaming = render({status: "streaming"});
            i18n.setLang("zh");
            return {
                label, zh: render({}).querySelector(".msg-author").textContent,
                collapsed, outbound: peerDirectionSvg("peer_sent").includes(wrap.querySelector(".peer-dir-icon path").getAttribute("d")),
                expanded: fold.open && wrap.classList.contains("is-peer-expanded"),
                trace: !!body.querySelector(".work-trace"), dispatch: !!body.querySelector(".coord-dispatch-row"),
                markdown: body.querySelector("strong")?.textContent,
                local: body.innerHTML.includes("/projects/" + state.activeProjectId + "/files/raw"),
                cards: !!wrap.querySelector(":scope > .choice-card") && !!wrap.querySelector(":scope > .approval-card"),
                ordinary: !!ordinary.querySelector(":scope > .msg-bubble") && !ordinary.querySelector(".peer-fold"),
                streaming: !streaming.querySelector(".peer-fold"),
            };
        })()""")
        self.assertEqual(result, dict(label="Replied to Project A · Delivered", zh="回复 Project A · 已送达",
                                     collapsed=True, outbound=True, expanded=True, trace=True, dispatch=True,
                                     markdown="Friday", local=True, cards=True, ordinary=True, streaming=True))

    async def test_cross_project_ask_to_channel_bound_peer(self):
        sender, desk, peer = self.create_channel_bound_peer()
        question, answer = "Which release is ready?", "The Friday release is ready."
        (self.root / "peer-mode").write_text(json.dumps({
            "to": "Release/notes", "question": question, "reply": answer,
        }))
        await self.open(thread=sender)
        await self.fill("#composer-input", "Ask the release notes Coordinator.")
        await self.click("#btn-send")
        await self.wait("q('.role-peer_reply') && q('#message-list').innerText.includes('We ship Friday.') "
                        "&& !q('#btn-stop').checkVisibility()")

        def message(thread, role):
            rows = [m for m in self.api(f"/api/threads/{thread}")["messages"] if m["role"] == role]
            self.assertEqual(len(rows), 1, (thread, role))
            return rows[0]

        sent = message(sender, "peer_sent")
        request = message(peer, "peer_request")
        receipt = message(sender, "peer_reply")
        self.assertEqual((sent["peer"]["thread_id"], sent["peer"]["message_id"]), (peer, request["id"]))
        self.assertEqual((request["content"], request["peer"]["thread_id"]), (question, sender))
        self.assertEqual((receipt["content"], receipt["peer"]["thread_id"], receipt["reply_to"]["message_id"]),
                         (answer, peer, sent["id"]))

        await self.open(thread=desk)
        await self.visible(".role-peer_audit .peer-exchange-link")
        audit = message(desk, "peer_audit")
        self.assertEqual((audit["content"], audit["peer"]["kind"], audit["peer"]["message_id"]),
                         ("", "ask", request["id"]))
        self.assertFalse(await self.cdp.eval_js("!!document.querySelector('.role-assistant, .role-peer_request')"))
        await self.click(".role-peer_audit .peer-exchange-link")
        await self.wait(f"location.hash === '#thread/{peer}' && q('.role-peer_request.message-search-highlight')")
        await self.wait("q('.role-assistant.is-peer-outbound .peer-fold')?.open === false")
        await self.click(".role-assistant .peer-exchange-link")
        await self.wait(f"""location.hash === '#thread/{sender}' &&
            q('.role-peer_reply.message-search-highlight')?.dataset.msgId === '{receipt["id"]}' &&
            q('.role-peer_reply .peer-fold')?.open""")
        status, raw = self.channel_request("GET", "/channel/v1/outbox")
        self.assertEqual(status, 200, raw)
        self.assertEqual(json.loads(raw)["items"], [])

    async def test_front_desk_forwards_ask_to_bound_peer(self):
        sender, target_desk, peer = self.create_channel_bound_peer()
        desk = self.new_project("Intake")["coordinator"]["id"]
        note = "Please verify the Friday release.\n    Include the date."
        (self.root / "peer-mode").write_text(json.dumps({
            "to": desk, "forward_to": "Release/notes", "note": note,
            "question": "When do we ship?", "reply": "Friday.",
        }))
        await self.open(thread=sender)
        await self.fill("#composer-input", "Ask intake about the release.")
        await self.click("#btn-send")
        await self.wait("q('.role-peer_reply') && q('#message-list').innerText.includes('We ship Friday.')")
        replies = [m for m in self.api(f"/api/threads/{sender}")["messages"] if m["role"] == "peer_reply"]
        self.assertEqual([(m["content"], m["peer"]["thread_id"]) for m in replies], [("Friday.", peer)])
        await self.open(thread=desk)
        await self.wait("q('.role-peer_request .msg-author')?.innerText.includes('Forwarded to Release/notes')")
        await self.click(".role-peer_request .peer-exchange-link")
        await self.wait(f"location.hash === '#thread/{peer}' && q('.role-peer_request .msg-author')?.innerText.includes('Forwarded by Intake')")
        await self.wait(f"q('.role-peer_request').textContent.includes({json.dumps(note)})")
        self.assertEqual(await self.cdp.eval_js("getComputedStyle(document.querySelector('.peer-forward-note')).whiteSpace"), "pre-wrap")
        audits = [m for m in self.api(f"/api/threads/{target_desk}")["messages"] if m["role"] == "peer_audit"]
        self.assertEqual([(m["content"], m["peer"]["thread_id"]) for m in audits], [("", peer)])
        status, raw = self.channel_request("GET", "/channel/v1/outbox")
        self.assertEqual(status, 200, raw)
        self.assertEqual(json.loads(raw)["items"], [])

    async def test_coordinator_notify_and_silent_audit_cards(self):
        a, desk, peer = self.create_channel_bound_peer()
        body = "A private notification body."
        (self.root / "peer-mode").write_text(json.dumps({"to": "Release/notes", "notify": True, "question": body}))
        await self.open(thread=a)
        self.api(f"/api/threads/{a}/messages", "POST", {"content": "Notify release notes."})
        await self.wait("q('.role-peer_sent .msg-author')?.textContent.includes('Delivered')")
        self.assertFalse(await self.cdp.eval_js("!!document.querySelector('.role-peer_reply')"))
        await self.click(".role-peer_sent .peer-fold > summary")
        self.assertIn(body, await self.cdp.eval_js("document.querySelector('.role-peer_sent .msg-bubble').innerText"))
        for mobile, width, height in ((False, 1440, 900), (True, 390, 844)):
            await self.open(width, height, mobile=mobile, thread=desk)
            if mobile:
                await self.cdp.eval_js("document.getElementById('btn-lang').click()")
            await self.visible(".role-peer_audit .peer-exchange-link")
            audit = await self.cdp.eval_js("document.querySelector('.role-peer_audit').innerText")
            self.assertIn("通知了" if mobile else "notified", audit)
            self.assertIn("Release/notes", audit)
            self.assertNotIn(body, audit)
            self.assertFalse(await self.cdp.eval_js("!!document.querySelector('.role-assistant, .role-peer_audit details, .role-peer_audit .fold-caret')"))
            await self.click(".role-peer_audit .peer-exchange-link", touch=mobile)
            await self.wait(f"location.hash === '#thread/{peer}' && q('.role-peer_notify')")
            await self.wait(f"q('.role-peer_notify .msg-bubble').innerText.includes({json.dumps(body)})")

    async def test_peer_transcripts_and_exchange_links(self):
        details = "\n\n".join(f"Milestone {i} includes build and release checks." for i in range(24))
        mode = self.root / "peer-mode"
        mode.write_text(json.dumps({
            "question": f"When do we ship?\n\n![Schedule](schedule.png)\n\n{details}\n\n**Last question.**",
            "reply": f"The release is scheduled for Friday.\n\n{details}\n\n**Last answer.**",
        }))
        planning, release = (self.new_project(name) for name in ("Planning", "Release"))
        a, b = (project["coordinator"]["id"] for project in (planning, release))
        (self.scan / "planning" / "schedule.png").write_bytes(go_chrome_harness.solid_png(480, 320))
        await self.open(thread=a)
        self.api(f"/api/threads/{a}/messages", "POST", {"content": "Confirm the release date."})
        await self.wait("q('.role-peer_reply') && q('#message-list').innerText.includes('We ship Friday.') "
                        "&& !q('#btn-stop').checkVisibility()")
        await self.wait("q('.role-peer_sent .peer-fold')?.open === false")
        # Open at the live edge, before any user scroll. ResizeObserver and the lazy
        # image load must both preserve the summary bar position.
        await self.wait("q('#messages-container').scrollHeight - q('#messages-container').clientHeight "
                        "- q('#messages-container').scrollTop <= 1")
        sent_top = "document.querySelector('.role-peer_sent').getBoundingClientRect().top"
        initial_top = await self.cdp.eval_js(sent_top)
        self.assertEqual(await self.cdp.eval_js("document.querySelector('.role-peer_sent .msg-bubble img').naturalWidth"), 0)
        await self.click(".role-peer_sent .peer-fold > summary")
        two_frames = "new Promise(done => requestAnimationFrame(() => requestAnimationFrame(() => done(true))))"
        await self.cdp.eval_js(two_frames)
        self.assertAlmostEqual(await self.cdp.eval_js(sent_top), initial_top, delta=1)
        await self.wait("q('.role-peer_sent .msg-bubble img')?.naturalWidth === 480")
        await self.cdp.eval_js(two_frames)
        self.assertAlmostEqual(await self.cdp.eval_js(sent_top), initial_top, delta=1)
        await self.wait("""(() => {
            const view = q('#messages-container').getBoundingClientRect();
            const fold = q('.role-peer_sent .peer-fold');
            const header = q('.role-peer_sent .peer-meta').getBoundingClientRect();
            return fold.open === true && header.top >= view.top - 1
                && header.bottom <= view.bottom + 1;
        })()""")
        await self.visible("#btn-scroll-bottom")
        await self.click(".role-peer_sent .peer-fold > summary")
        await self.cdp.eval_js(two_frames)
        self.assertAlmostEqual(await self.cdp.eval_js(sent_top), initial_top, delta=1)
        await self.wait("q('#btn-scroll-bottom').classList.contains('hidden')")
        await self.click(".role-peer_sent .peer-fold > summary")
        sent_height = "document.querySelector('.role-peer_sent').offsetHeight"
        # A language change rebuilds the timeline. A new turn arrives over the live socket.
        await self.toggle_language()
        await self.wait("q('.role-peer_sent .msg-author')?.textContent === '发给 Release' && q('.role-peer_sent .peer-fold')?.open === true")
        opened_height = await self.cdp.eval_js(sent_height)
        await self.scroll_chat_to(140)
        reading_position = await self.cdp.eval_js(sent_top)
        mode.unlink()
        self.set_reply("The follow-up is complete.")
        self.api(f"/api/threads/{a}/messages", "POST", {"content": "Check the release once more."})
        await self.wait("q('#message-list').innerText.includes('The follow-up is complete.')")
        self.assertEqual(await self.cdp.eval_js(sent_height), opened_height)
        self.assertAlmostEqual(await self.cdp.eval_js(sent_top), reading_position, delta=1)
        for project, role in ((release, "peer_request"), (planning, "peer_sent")):
            pid = project["project"]["id"]
            tid = project["coordinator"]["id"]
            await self.click("#btn-project-switcher")
            await self.click(f'.project-switcher-row[data-project-id="{pid}"] .project-switcher-option')
            await self.wait(f"location.hash === '#thread/{tid}' && q('.role-{role}')")
        await self.wait("q('.role-peer_sent .peer-fold')?.open === true")
        await self.visible(".role-peer_sent strong")
        await self.click(".role-peer_sent .peer-fold > summary")
        self.assertFalse(await self.cdp.eval_js("!!document.querySelector(':is(.role-user,.role-assistant) .peer-fold')"))
        out = os.environ.get("TERRACE_CAPTURE_PEER_SCREENSHOTS")

        async def inspect(side, selector, expected):
            await self.wait(f"q('{selector} .msg-author')?.textContent === {json.dumps(expected)}")
            bounds = await self.cdp.eval_js(f"""(() => {{
                const row = document.querySelector('{selector}');
                const link = row.querySelector('.peer-exchange-link');
                const r = link.getBoundingClientRect();
                return link.checkVisibility() && r.width > 0 && r.left >= 0 && r.right <= innerWidth
                    && document.documentElement.scrollWidth <= innerWidth;
            }})()""")
            self.assertTrue(bounds)
            summary = f"{selector} .peer-fold > summary"
            is_reply = selector == ".role-peer_reply"
            preview_start = "The release is scheduled for Friday." if is_reply else "When do we ship?"
            last_line = "Last answer." if is_reply else "Last question."
            metrics = await self.cdp.eval_js(f"""(() => {{
                const row = document.querySelector('{selector}');
                const fold = row.querySelector('.peer-fold');
                const preview = row.querySelector('.peer-preview');
                const summaryRect = row.querySelector('.peer-fold > summary').getBoundingClientRect();
                return [preview.textContent.startsWith({json.dumps(preview_start)}),
                    summaryRect.height <= 46,
                    fold.open,
                    row.querySelector('.msg-bubble').checkVisibility()];
            }})()""")
            self.assertEqual(metrics, [True, True, False, False])
            if device == "mobile":
                self.assertTrue(await self.cdp.eval_js(f"""(() => {{
                    const r = document.querySelector('{summary}').getBoundingClientRect();
                    return r.width >= 32 && r.height >= 32;
                }})()"""))
            await self.cdp.eval_js(f"document.querySelector('{selector}').scrollIntoView({{block:'start', behavior:'instant'}})")
            row_top = f"document.querySelector('{selector}').getBoundingClientRect().top"
            collapsed_top = await self.cdp.eval_js(row_top)
            await self.click(summary, touch=device == "mobile")
            await self.wait(f"q('{selector} .peer-fold')?.open === true && "
                            f"q('{selector} .msg-bubble strong')?.checkVisibility() && "
                            f"q('{selector} .msg-bubble strong').textContent === {json.dumps(last_line)}")
            self.assertAlmostEqual(await self.cdp.eval_js(row_top), collapsed_top, delta=1)
            if is_reply:
                await self.visible(f"{selector} .msg-reply-quote")
            await self.click(summary, touch=device == "mobile")
            await self.wait(f"q('{selector} .peer-fold')?.open === false")
            if out:
                path = Path(out)
                path.mkdir(parents=True, exist_ok=True)
                shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
                (path / f"{device}-{lang}-{side}.png").write_bytes(base64.b64decode(shot["data"]))

        # The exchange link scrolls to the answer. Inspect its neighboring question after landing.
        await self.cdp.send("Emulation.setEmulatedMedia", {
            "features": [{"name": "prefers-reduced-motion", "value": "reduce"}],
        })
        for device, width, height in [("desktop", 1440, 900), ("mobile", 390, 844)]:
            await self.cdp.set_viewport(width, height, mobile=device == "mobile")
            for lang in ("en", "zh"):
                await self.cdp.eval_js(f"""if (document.documentElement.lang !== '{'zh-CN' if lang == 'zh' else 'en'}')
                    document.getElementById('btn-lang').click()""")
                await inspect("sender", ".role-peer_reply", "Reply from Release" if lang == "en" else "来自 Release 的回复")
                await self.click(".role-peer_reply .peer-exchange-link", touch=device == "mobile")
                await self.wait(f"location.hash === '#thread/{b}' && q('.role-assistant.message-search-highlight')")
                await self.wait("q('.role-assistant.is-peer-outbound .peer-fold')?.open === true && "
                                "q('.role-assistant .peer-body strong')?.checkVisibility()")
                await inspect("receiver", ".role-peer_request", "Question from Planning" if lang == "en" else "来自 Planning 的提问")
                await self.click(".role-peer_request .peer-exchange-link", touch=device == "mobile")
                await self.wait(f"location.hash === '#thread/{a}' && q('.role-peer_sent.message-search-highlight')")
                await self.wait("q('.role-peer_sent .peer-fold')?.open === true && "
                                "q('.role-peer_sent strong').checkVisibility()")
                await self.wait("""(() => {
                    const header = q('.role-peer_sent .peer-meta').getBoundingClientRect();
                    const view = q('#messages-container').getBoundingClientRect();
                    return header.top >= view.top - 1 && header.bottom <= view.bottom + 1;
                })()""")
                await self.click(".role-peer_sent .peer-fold > summary", touch=device == "mobile")

    async def test_peer_image_expands_at_bottom_after_its_dimensions_arrive(self):
        a, b = [self.new_project(name)["coordinator"]["id"] for name in ("Planning", "Release")]
        (self.scan / "planning" / "chart.png").write_bytes(go_chrome_harness.solid_png(480, 320))
        await self.cdp.send("Emulation.setEmulatedMedia", {
            "features": [{"name": "prefers-reduced-motion", "value": "reduce"}],
        })
        await self.open(thread=b)
        self.set_reply("\n\n".join(f"Previous note {i}" for i in range(65)))
        self.api(f"/api/threads/{b}/messages", "POST", {"content": "Review the history."})
        await self.wait("q('#message-list').innerText.includes('Previous note 64') && !q('#btn-stop').checkVisibility()")
        (self.root / "peer-mode").write_text(json.dumps({"question": "![Chart](chart.png)", "reply": "Chart received."}))
        self.api(f"/api/threads/{a}/messages", "POST", {"content": "Send the chart."})
        await self.wait("q('.role-peer_request img')?.naturalWidth === 0 && q('#message-list').innerText.includes('Chart received.') "
                        "&& !q('#btn-stop').checkVisibility()")
        await self.wait("q('#messages-container').scrollHeight - q('#messages-container').clientHeight "
                        "- q('#messages-container').scrollTop <= 1")
        # Hold the actual image response. Leave space for the expanded fold and
        # image placeholder so the reader is still at the bottom when an unrelated turn arrives first.
        height = await self.cdp.eval_js("""(() => {
            const box = document.querySelector('#messages-container');
            return innerHeight + box.scrollHeight - box.clientHeight + 140;
        })()""")
        await self.cdp.set_viewport(1440, height)
        await self.cdp.send("Fetch.enable", {"patterns": [{"urlPattern": "*/files/raw?*chart.png*"}]})
        await self.click(".role-peer_request .peer-fold > summary")
        frames = "new Promise(r => requestAnimationFrame(() => requestAnimationFrame(() => r(true))))"
        await self.cdp.eval_js(frames)
        self.assertEqual(await self.cdp.eval_js("document.querySelector('.role-peer_request img').naturalWidth"), 0)
        (self.root / "peer-mode").unlink()
        self.set_reply("\n\n".join(f"Delivery note {i}" for i in range(12)))
        self.api(f"/api/threads/{b}/messages", "POST", {"content": "List the delivery notes."})
        await self.wait("q('#message-list').innerText.includes('Delivery note 11') && !q('#btn-stop').checkVisibility()")
        await self.cdp.eval_js(frames)
        gap = """(() => { const b = document.querySelector('#messages-container');
            return b.scrollHeight - b.clientHeight - b.scrollTop; })()"""
        self.assertLessEqual(await self.cdp.eval_js(gap), 1)
        await self.wheel_chat(120)  # No movement is possible beyond the bottom.
        header_top = "document.querySelector('.role-peer_request .peer-meta').getBoundingClientRect().top"
        before = await self.cdp.eval_js(header_top)
        await self.cdp.send("Fetch.disable")
        await self.wait("q('.role-peer_request img').naturalWidth === 480")
        await self.cdp.eval_js(frames)
        self.assertAlmostEqual(await self.cdp.eval_js(header_top), before, delta=1)

    async def test_peer_exchange_cards_visual_distinction_and_overflow(self):
        planning = self.new_project("Planning")
        primary = self.new_project("Release")
        secondary = self.new_project("Security")
        primary_id = primary["project"]["id"]
        secondary_id = secondary["project"]["id"]
        # Assign real Terrace project colors: an extended preset (data-accent-pair) and a custom hex.
        self.api(f"/api/projects/{primary_id}", "PATCH", {"theme_color": "crimson", "pinned": True})
        self.api(f"/api/projects/{secondary_id}", "PATCH", {"theme_color": "#2a7f62", "pinned": True})
        sender = planning["coordinator"]["id"]

        rich_reply = (
            "The Friday release candidate passed verification for `terrace.peer.exchange.v1`.\n\n"
            "```bash\n"
            "terrace verify --target release-candidate-20261217 --strict-checksums --format json\n"
            "```\n\n"
            "| Component | Artifact Bundle | Verification Checksum | Status |\n"
            "| --- | --- | --- | --- |\n"
            "| Gateway | terrace-gateway-linux-amd64.tar.gz | sha256:9f86d081884c7d659a2feaa0c55ad015 | Passed |\n"
            "| Frontend | terrace-static-assets-bundle.tar.gz | sha256:4b227777d4dd1fc61c6f884f48641d02 | Passed |\n"
        )
        mode = self.root / "peer-mode"
        mode.write_text(json.dumps({
            "to": primary_id,
            "question": "Share the release verification table and command snippet for Friday.",
            "reply": rich_reply,
        }))
        await self.open(thread=sender)
        self.api(f"/api/threads/{sender}/messages", "POST", {"content": "Check release status."})
        await self.wait("q('.role-peer_reply') && q('#message-list').innerText.includes('We ship Friday.') "
                        "&& !q('#btn-stop').checkVisibility()")

        mode.write_text(json.dumps({
            "to": secondary_id,
            "notify": True,
            "question": "Heads-up: Friday release verification passed; freeze window opens at 18:00 UTC.",
        }))
        self.api(f"/api/threads/{sender}/messages", "POST", {"content": "Notify secondary team."})
        await self.wait("document.querySelectorAll('.role-peer_sent').length === 2 "
                        "&& !q('#btn-stop').checkVisibility()")

        await self.click(".role-peer_reply .peer-fold > summary")
        await self.wait("q('.role-peer_reply .peer-fold')?.open === true && q('.role-peer_reply .msg-bubble table')?.checkVisibility()")
        await self.assert_fold_selection_is_quiet(".role-peer_reply .peer-fold")

        for device, width, height in (("desktop", 1440, 900), ("mobile", 390, 844)):
            await self.cdp.set_viewport(width, height, mobile=device == "mobile")
            for theme in ("light", "dark"):
                await self.choose_theme(theme, via_js=True)
                await self.wait(
                    f"document.documentElement.dataset.theme === {json.dumps(theme)} && "
                    "Array.from(document.querySelectorAll('.pinned-project-row .project-color-dot'))"
                    ".every(el => el.getAnimations().length === 0)"
                )
                report = await self.cdp.eval_js(f"""(() => {{
                    const reply = document.querySelector('.role-peer_reply');
                    const replyFold = reply.querySelector('.peer-fold');
                    const replyBody = replyFold.querySelector('.event-fold-body');
                    const sents = Array.from(document.querySelectorAll('.role-peer_sent'));
                    const firstSent = sents[0];
                    const secondSent = sents[1];
                    const secondFold = secondSent.querySelector('.peer-fold');
                    let assistant = reply.nextElementSibling;
                    while (assistant && !assistant.classList.contains('role-assistant')) {{
                        assistant = assistant.nextElementSibling;
                    }}
                    const pageBg = getComputedStyle(document.documentElement).backgroundColor;
                    const replyFoldCs = getComputedStyle(replyFold);
                    const replyBodyCs = getComputedStyle(replyBody);
                    const secondFoldCs = getComputedStyle(secondFold);
                    const replyBubbleCs = getComputedStyle(reply.querySelector('.msg-bubble'));
                    const assistantCs = getComputedStyle(assistant);
                    const assistantBubbleCs = getComputedStyle(assistant.querySelector('.msg-bubble'));
                    const dot = reply.querySelector('.peer-project-dot');
                    const dotRect = dot.getBoundingClientRect();
                    const dirRect = reply.querySelector('.peer-dir-icon svg.peer-dir-ico').getBoundingClientRect();
                    const jump = reply.querySelector('.peer-exchange-link');
                    const jumpCs = getComputedStyle(jump);
                    const jumpIcon = jump.querySelector('svg.peer-jump-ico');
                    const sidebarDot = document.querySelector(
                        '.pinned-project-row[data-project-id={json.dumps(primary_id)}] .project-color-dot'
                    );
                    const secondSidebarDot = document.querySelector(
                        '.pinned-project-row[data-project-id={json.dumps(secondary_id)}] .project-color-dot'
                    );
                    const secondDot = secondSent.querySelector('.peer-project-dot');
                    const replyRect = replyFold.getBoundingClientRect();
                    const collapsedRect = secondFold.getBoundingClientRect();
                    const tableWrapRect = reply.querySelector('.md-table-wrap').getBoundingClientRect();
                    return {{
                        replyClasses: Array.from(reply.classList),
                        firstSentClasses: Array.from(firstSent.classList),
                        usesEventFold: replyFold.tagName === 'DETAILS' && replyFold.classList.contains('event-fold'),
                        collapsedCompactSingleLine: secondFold.open === false && collapsedRect.height <= 46,
                        noInlineMarkUnreadInFold: !replyBody.querySelector('.mark-unread-btn'),
                        primaryProjectColor: reply.dataset.projectColor,
                        firstSentProjectColor: firstSent.dataset.projectColor,
                        secondaryProjectColor: secondSent.dataset.projectColor,
                        primaryHasAccentPair: reply.hasAttribute('data-accent-pair'),
                        secondaryHasAccentPair: secondSent.hasAttribute('data-accent-pair'),
                        dotMatchesSwitcher: Boolean(sidebarDot)
                            && getComputedStyle(dot).backgroundColor === getComputedStyle(sidebarDot).backgroundColor,
                        secondDotMatchesSwitcher: Boolean(secondSidebarDot && secondDot)
                            && getComputedStyle(secondDot).backgroundColor === getComputedStyle(secondSidebarDot).backgroundColor,
                        stripeColorsDiffer: replyFoldCs.borderLeftColor !== secondFoldCs.borderLeftColor,
                        jumpDemotedQuiet: !jump.classList.contains('inline-open-btn')
                            && parseFloat(jumpCs.borderTopWidth) === 0
                            && jumpCs.backgroundColor === 'rgba(0, 0, 0, 0)'
                            && Boolean(jumpIcon)
                            && Boolean(jump.getAttribute('aria-label'))
                            && jump.textContent.trim() === '',
                        replyBgDistinctFromPage: replyBodyCs.backgroundColor !== pageBg && replyBodyCs.backgroundColor !== 'rgba(0, 0, 0, 0)',
                        replyBgDistinctFromAssistant: replyBodyCs.backgroundColor !== assistantCs.backgroundColor,
                        replyBorders: [
                            parseFloat(replyFoldCs.borderTopWidth),
                            parseFloat(replyFoldCs.borderRightWidth),
                            parseFloat(replyFoldCs.borderBottomWidth),
                            parseFloat(replyFoldCs.borderLeftWidth),
                        ],
                        accentStripeDistinct: replyFoldCs.borderLeftColor !== replyFoldCs.borderTopColor,
                        assistantBorderless: parseFloat(assistantCs.borderTopWidth) === 0
                            && parseFloat(assistantCs.borderLeftWidth) === 0
                            && assistantCs.backgroundColor === 'rgba(0, 0, 0, 0)'
                            && parseFloat(assistantBubbleCs.borderTopWidth) === 0
                            && assistantBubbleCs.backgroundColor === 'rgba(0, 0, 0, 0)',
                        peerFontSmaller: parseFloat(replyBubbleCs.fontSize) < parseFloat(assistantBubbleCs.fontSize),
                        dotVisible: dotRect.width >= 6.5 && dotRect.height >= 6.5,
                        dirVisible: dirRect.width >= 10 && dirRect.height >= 10,
                        noPageOverflow: document.documentElement.scrollWidth <= innerWidth,
                        noCardOverflow: replyRect.right <= innerWidth + 1 && replyFold.scrollWidth <= replyFold.clientWidth + 1,
                        tableContained: tableWrapRect.right <= replyRect.right + 1,
                    }};
                }})()""")
                with self.subTest(device=device, theme=theme):
                    self.assertIn("is-peer", report["replyClasses"])
                    self.assertIn("is-peer-inbound", report["replyClasses"])
                    self.assertIn("is-peer-expanded", report["replyClasses"])
                    self.assertIn("is-peer", report["firstSentClasses"])
                    self.assertIn("is-peer-outbound", report["firstSentClasses"])
                    self.assertTrue(report["usesEventFold"], report)
                    self.assertTrue(report["collapsedCompactSingleLine"], report)
                    self.assertTrue(report["noInlineMarkUnreadInFold"], report)
                    self.assertEqual(report["primaryProjectColor"], "crimson", report)
                    self.assertEqual(report["firstSentProjectColor"], "crimson", report)
                    self.assertEqual(report["secondaryProjectColor"], "#2a7f62", report)
                    self.assertTrue(report["primaryHasAccentPair"], report)
                    self.assertTrue(report["secondaryHasAccentPair"], report)
                    self.assertTrue(report["dotMatchesSwitcher"], report)
                    self.assertTrue(report["secondDotMatchesSwitcher"], report)
                    self.assertTrue(report["stripeColorsDiffer"], report)
                    self.assertTrue(report["jumpDemotedQuiet"], report)
                    self.assertTrue(report["replyBgDistinctFromPage"], report)
                    self.assertTrue(report["replyBgDistinctFromAssistant"], report)
                    self.assertEqual(report["replyBorders"], [1.0, 1.0, 1.0, 3.0], report)
                    self.assertTrue(report["accentStripeDistinct"], report)
                    self.assertTrue(report["assistantBorderless"], report)
                    self.assertTrue(report["peerFontSmaller"], report)
                    self.assertTrue(report["dotVisible"], report)
                    self.assertTrue(report["dirVisible"], report)
                    self.assertTrue(report["noPageOverflow"], report)
                    self.assertTrue(report["noCardOverflow"], report)
                    self.assertTrue(report["tableContained"], report)

        # Live project color update syncs rendered peer cards without reloading.
        self.api(f"/api/projects/{primary_id}", "PATCH", {"theme_color": "blue"})
        await self.wait("q('.role-peer_reply')?.dataset.projectColor === 'blue' "
                        "&& !q('.role-peer_reply')?.hasAttribute('data-accent-pair')")

    async def test_cross_project_peer_jump_lands_accurately_with_history_and_cache(self):
        """Jumping to a peer message in a long thread (has_more=true, unread divider, cached switch,
        or older earlier_messages target) lands cleanly on the target without smooth-scroll hijacking."""
        alpha = self.new_project("Alpha")
        beta = self.new_project("Beta")
        alpha_id, beta_id = alpha["project"]["id"], beta["project"]["id"]
        alpha_tid, beta_tid = alpha["coordinator"]["id"], beta["coordinator"]["id"]
        # Give Beta an active desktop worker split pane so cached revalidation exercises layout width.
        self.api(f"/api/projects/{beta_id}/threads", "POST", {
            "title": "Beta worker", "workspace_mode": "shared", "auto_start": False,
        })

        # Seed 56 synthetic messages into Beta (so has_more=true) including an older peer pair (>45 msgs back).
        from datetime import datetime, timedelta, timezone
        start = datetime.now(timezone.utc) - timedelta(minutes=15)
        old_sent_id = "msg_old_beta_sent"
        old_req_id = "msg_old_alpha_req"
        old_sent_peer = json.dumps({
            "kind": "ask", "state": "answered",
            "project_id": alpha_id, "thread_id": alpha_tid, "message_id": old_req_id,
            "from": "Beta", "to": "Alpha",
        })
        old_req_peer = json.dumps({
            "kind": "ask",
            "project_id": beta_id, "thread_id": beta_tid, "message_id": old_sent_id,
            "from": "Beta", "to": "Alpha",
        })
        filler = "\n\n".join(f"Synthetic milestone note line {k}." for k in range(4))
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            for i in range(56):
                ts = (start + timedelta(seconds=i * 5)).isoformat().replace("+00:00", "Z")
                if i == 6:
                    db.execute(
                        "INSERT INTO messages(id, thread_id, role, author_label, content, peer_json, status, created_at) "
                        "VALUES (?, ?, 'peer_sent', 'Alpha', ?, ?, 'done', ?)",
                        (old_sent_id, beta_tid, "Earlier synthetic question from Beta to Alpha.", old_sent_peer, ts),
                    )
                    db.execute(
                        "INSERT INTO messages(id, thread_id, role, author_label, content, peer_json, status, created_at) "
                        "VALUES (?, ?, 'peer_request', 'Beta', ?, ?, 'done', ?)",
                        (old_req_id, alpha_tid, "Earlier synthetic question from Beta to Alpha.", old_req_peer, ts),
                    )
                else:
                    role = "user" if i % 2 == 0 else "assistant"
                    db.execute(
                        "INSERT INTO messages(id, thread_id, role, content, status, created_at) "
                        "VALUES (?, ?, ?, ?, 'done', ?)",
                        (f"msg_beta_hist_{i:03d}", beta_tid, role, f"History entry {i}.\n\n{filler}", ts),
                    )
        # Mark read watermark 4 messages before the tail so Beta also shows an unread divider.
        self.api(f"/api/threads/{beta_tid}/read", "POST", {"message_id": "msg_beta_hist_051"})

        # Trigger a fresh live peer ask from Beta -> Alpha so the target peer_sent sits right at the bottom of Beta.
        (self.root / "peer-mode").write_text(json.dumps({
            "to": alpha_id,
            "question": "Latest synthetic question at the bottom of Beta.",
            "reply": "Latest synthetic answer from Alpha.",
        }))
        self.api(f"/api/threads/{beta_tid}/messages", "POST", {"content": "Ask Alpha the latest status."})
        # Wait until Beta has the reply and Alpha has the corresponding peer_request.
        deadline = time.monotonic() + 20
        latest_req_id = latest_sent_id = ""
        while time.monotonic() < deadline:
            beta_msgs = self.api(f"/api/threads/{beta_tid}")["messages"]
            alpha_msgs = self.api(f"/api/threads/{alpha_tid}")["messages"]
            sents = [m for m in beta_msgs if m["role"] == "peer_sent" and m["id"] != old_sent_id]
            reqs = [m for m in alpha_msgs if m["role"] == "peer_request" and m["id"] != old_req_id]
            if sents and reqs and any(m["role"] == "peer_reply" for m in beta_msgs):
                latest_sent_id, latest_req_id = sents[-1]["id"], reqs[-1]["id"]
                break
            await asyncio.sleep(0.1)
        self.assertTrue(latest_sent_id and latest_req_id)

        # Intentionally keep default motion (NO prefers-reduced-motion: reduce!) to catch smooth-scroll hijacks.
        await self.open(1440, 900, thread=alpha_tid)
        await self.wait(f"q('[data-msg-id=\"{latest_req_id}\"] .peer-exchange-link')")

        async def assert_landed(expected_tid: str, expected_mid: str, *, expect_no_extra_history: bool):
            await self.wait(
                f"location.hash === '#thread/{expected_tid}' && "
                f"q('[data-msg-id=\"{expected_mid}\"].message-search-highlight')"
            )
            # Allow any smooth scroll, scroll listeners, ResizeObserver, or summary revalidation to settle.
            await asyncio.sleep(0.45)
            state = await self.cdp.eval_js(f"""(() => {{
                const box = document.querySelector('#messages-container');
                const row = box.querySelector('[data-msg-id={json.dumps(expected_mid)}]');
                const view = box.getBoundingClientRect();
                const rect = row ? row.getBoundingClientRect() : null;
                return {{
                    found: Boolean(row),
                    visibleInViewport: Boolean(rect && rect.top >= view.top - 2 && rect.top < view.bottom - 30 && rect.bottom > view.top + 30),
                    rowCount: document.querySelectorAll('#message-list .msg-wrap').length,
                    scrollTop: box.scrollTop,
                    maxTop: Math.max(0, box.scrollHeight - box.clientHeight),
                    rectTop: rect ? Math.round(rect.top - view.top) : null,
                    viewHeight: Math.round(view.height),
                }};
            }})()""")
            self.assertTrue(state["found"], state)
            self.assertTrue(state["visibleInViewport"], state)
            if expect_no_extra_history:
                self.assertLessEqual(state["rowCount"], 46, state)

        # 1. Uncached jump: Alpha -> Beta (target at bottom of 60-msg thread with has_more=true & unread divider).
        await self.click(f'[data-msg-id="{latest_req_id}"] .peer-exchange-link')
        await assert_landed(beta_tid, latest_sent_id, expect_no_extra_history=True)

        # 2. Cached jump back to Alpha, then cached jump back to Beta (warm projectSnapshotCache & message cache).
        await self.click(f'[data-msg-id="{latest_sent_id}"] .peer-exchange-link')
        await assert_landed(alpha_tid, latest_req_id, expect_no_extra_history=True)

        await self.click(f'[data-msg-id="{latest_req_id}"] .peer-exchange-link')
        await assert_landed(beta_tid, latest_sent_id, expect_no_extra_history=True)

        # 3. Jump to older earlier_messages target (>45 messages before Beta's tail).
        await self.click(f'[data-msg-id="{latest_sent_id}"] .peer-exchange-link')
        await assert_landed(alpha_tid, latest_req_id, expect_no_extra_history=True)
        await self.click(f'[data-msg-id="{old_req_id}"] .peer-exchange-link')
        await assert_landed(beta_tid, old_sent_id, expect_no_extra_history=False)
        await self.visible(".message-search-separator")

    async def test_cross_project_peer_jump_scroll_state_machine(self):
        """Regression coverage for the 3 post-jump scroll state-machine interactions:
        (1) jumping to a bottom target restores stickToBottom / WS auto-follow after pin expiry,
        (2) sending right after jumping to a mid-thread target scrolls to bottom and stays there,
        (3) manual scroll during a delayed cached jump fetch aborts jump focus and keeps top auto-pagination working."""
        from datetime import datetime, timedelta, timezone

        alpha = self.new_project("Alpha")
        beta = self.new_project("Beta")
        alpha_id, beta_id = alpha["project"]["id"], beta["project"]["id"]
        alpha_tid, beta_tid = alpha["coordinator"]["id"], beta["coordinator"]["id"]

        start = datetime.now(timezone.utc) - timedelta(minutes=20)
        mid_sent_id, mid_req_id = "msg_mid_beta_sent", "msg_mid_alpha_req"
        tail_sent_id, tail_req_id = "msg_tail_beta_sent", "msg_tail_alpha_req"
        filler = "\n\n".join(f"Synthetic progress paragraph {k}." for k in range(4))

        def peer_pair(sent_id: str, req_id: str):
            sent_peer = json.dumps({
                "kind": "ask", "state": "answered",
                "project_id": alpha_id, "thread_id": alpha_tid, "message_id": req_id,
                "from": "Beta", "to": "Alpha",
            })
            req_peer = json.dumps({
                "kind": "ask",
                "project_id": beta_id, "thread_id": beta_tid, "message_id": sent_id,
                "from": "Beta", "to": "Alpha",
            })
            return sent_peer, req_peer

        mid_sent_peer, mid_req_peer = peer_pair(mid_sent_id, mid_req_id)
        tail_sent_peer, tail_req_peer = peer_pair(tail_sent_id, tail_req_id)

        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            for i in range(56):
                ts = (start + timedelta(seconds=i * 5)).isoformat().replace("+00:00", "Z")
                if i == 28:
                    db.execute(
                        "INSERT INTO messages(id, thread_id, role, author_label, content, peer_json, status, created_at) "
                        "VALUES (?, ?, 'peer_sent', 'Alpha', ?, ?, 'done', ?)",
                        (mid_sent_id, beta_tid, "Mid-thread synthetic question from Beta to Alpha.", mid_sent_peer, ts),
                    )
                    db.execute(
                        "INSERT INTO messages(id, thread_id, role, author_label, content, peer_json, status, created_at) "
                        "VALUES (?, ?, 'peer_request', 'Beta', ?, ?, 'done', ?)",
                        (mid_req_id, alpha_tid, "Mid-thread synthetic question from Beta to Alpha.", mid_req_peer, ts),
                    )
                elif i == 55:
                    db.execute(
                        "INSERT INTO messages(id, thread_id, role, author_label, content, peer_json, status, created_at) "
                        "VALUES (?, ?, 'peer_sent', 'Alpha', ?, ?, 'done', ?)",
                        (tail_sent_id, beta_tid, "Bottom synthetic question from Beta to Alpha.", tail_sent_peer, ts),
                    )
                    db.execute(
                        "INSERT INTO messages(id, thread_id, role, author_label, content, peer_json, status, created_at) "
                        "VALUES (?, ?, 'peer_request', 'Beta', ?, ?, 'done', ?)",
                        (tail_req_id, alpha_tid, "Bottom synthetic question from Beta to Alpha.", tail_req_peer, ts),
                    )
                else:
                    role = "user" if i % 2 == 0 else "assistant"
                    db.execute(
                        "INSERT INTO messages(id, thread_id, role, content, status, created_at) "
                        "VALUES (?, ?, ?, ?, 'done', ?)",
                        (f"msg_beta_sm_{i:03d}", beta_tid, role, f"Synthetic entry {i}.\n\n{filler}", ts),
                    )

        # Keep default motion (no prefers-reduced-motion: reduce).
        await self.open(1440, 900, thread=alpha_tid)
        await self.wait(f"q('[data-msg-id=\"{tail_req_id}\"] .peer-exchange-link')")

        gap_expr = "(() => { const b = document.querySelector('#messages-container'); return b.scrollHeight - b.clientHeight - b.scrollTop; })()"

        # 1. Jump to a bottom-located message -> after 2.4s pin expires, WS arrivals still auto-follow to bottom.
        await self.click(f'[data-msg-id="{tail_req_id}"] .peer-exchange-link')
        await self.wait(
            f"location.hash === '#thread/{beta_tid}' && "
            f"q('[data-msg-id=\"{tail_sent_id}\"].message-search-highlight')"
        )
        await asyncio.sleep(0.25)
        self.assertLessEqual(await self.cdp.eval_js(gap_expr), 1)
        # Wait for the 2.4s highlight/pin window to expire.
        await self.wait(f"!q('[data-msg-id=\"{tail_sent_id}\"].message-search-highlight')")
        self.set_reply("\n\n".join(f"WebSocket follow-up paragraph {k}." for k in range(8)))
        self.api(f"/api/threads/{beta_tid}/messages", "POST", {"content": "Trigger WS arrival at bottom."})
        await self.wait("q('#message-list').innerText.includes('WebSocket follow-up paragraph 7') && !q('#btn-stop').checkVisibility()")
        await asyncio.sleep(0.4)
        bottom_state = await self.cdp.eval_js("""(() => {
            const box = document.querySelector('#messages-container');
            return {
                gap: box.scrollHeight - box.clientHeight - box.scrollTop,
                hasUnreadDivider: Boolean(document.querySelector('.unread-divider')),
            };
        })()""")
        self.assertLessEqual(bottom_state["gap"], 1, bottom_state)
        self.assertFalse(bottom_state["hasUnreadDivider"], bottom_state)

        # 2. Send a message right after jumping to a mid-thread target (while highlight/pin is still active).
        await self.click(f'[data-msg-id="{tail_sent_id}"] .peer-exchange-link')
        await self.wait(f"location.hash === '#thread/{alpha_tid}' && q('[data-msg-id=\"{mid_req_id}\"] .peer-exchange-link')")
        await self.click(f'[data-msg-id="{mid_req_id}"] .peer-exchange-link')
        await self.wait(
            f"location.hash === '#thread/{beta_tid}' && "
            f"q('[data-msg-id=\"{mid_sent_id}\"].message-search-highlight')"
        )
        deadline = time.monotonic() + 5
        mid_landed = None
        while time.monotonic() < deadline:
            mid_landed = await self.cdp.eval_js("""(async () => {
                const { conversationPanes } = await import('./static/app/state.js');
                const pane = conversationPanes.coordinator;
                const box = document.querySelector('#messages-container');
                return {
                    gap: box.scrollHeight - box.clientHeight - box.scrollTop,
                    pinToTarget: pane.messageSearch?.pinToTarget === true,
                    pending: pane.messageSearch?.pending === true,
                };
            })()""")
            if mid_landed["pinToTarget"] and not mid_landed["pending"]:
                break
            await asyncio.sleep(0.02)
        self.assertTrue(mid_landed["pinToTarget"], mid_landed)
        self.assertFalse(mid_landed["pending"], mid_landed)
        self.assertGreater(mid_landed["gap"], 300, mid_landed)
        # Immediately send from composer while search pin is active.
        self.set_reply("\n\n".join(f"Immediate send reply paragraph {k}." for k in range(6)))
        await self.fill("#composer-input", "Sent immediately after jump")
        await self.click("#btn-send")
        await self.wait("q('#message-list').innerText.includes('Immediate send reply paragraph 5') && !q('#btn-stop').checkVisibility()")
        await asyncio.sleep(0.4)
        after_send = await self.cdp.eval_js("""(async () => {
            const { conversationPanes } = await import('./static/app/state.js');
            const pane = conversationPanes.coordinator;
            const box = document.querySelector('#messages-container');
            return {
                gap: box.scrollHeight - box.clientHeight - box.scrollTop,
                pinToTarget: pane.messageSearch?.pinToTarget === true,
                stickToBottom: pane.stickToBottom === true,
            };
        })()""")
        self.assertLessEqual(after_send["gap"], 1, after_send)
        self.assertFalse(after_send["pinToTarget"], after_send)
        self.assertTrue(after_send["stickToBottom"], after_send)
        # Still anchored at bottom after the original 2.4s timer expires.
        await self.wait(f"!q('[data-msg-id=\"{mid_sent_id}\"].message-search-highlight')")
        await asyncio.sleep(0.15)
        self.assertLessEqual(await self.cdp.eval_js(gap_expr), 1)

        # 3. Manual scroll during a delayed cached jump fetch aborts focus and preserves top auto-pagination.
        await self.click(f'[data-msg-id="{tail_sent_id}"] .peer-exchange-link')
        await self.wait(f"location.hash === '#thread/{alpha_tid}' && q('[data-msg-id=\"{tail_req_id}\"] .peer-exchange-link')")
        await self.cdp.eval_js("performance.clearResourceTimings()")
        await self.cdp.send("Fetch.enable", {"patterns": [{"urlPattern": f"*/api/threads/{beta_tid}?message_id=*"}]})
        try:
            await self.click(f'[data-msg-id="{tail_req_id}"] .peer-exchange-link')
            await self.wait(
                f"location.hash === '#thread/{beta_tid}' && "
                "document.querySelectorAll('#message-list .msg-wrap').length >= 40"
            )
            initial_rows = await self.cdp.eval_js("document.querySelectorAll('#message-list .msg-wrap').length")
            in_flight_before = await self.cdp.eval_js(
                f"performance.getEntriesByType('resource').filter(e => e.name.includes('/api/threads/{beta_tid}?message_id=')).length"
            )
            self.assertEqual(in_flight_before, 0)
            # Manually wheel up near the top while the jump fetch is paused in flight.
            await self.scroll_chat_to(80)
            await self.wait(f"document.querySelectorAll('#message-list .msg-wrap').length > {initial_rows}")
            await asyncio.sleep(0.15)
            before_release = await self.cdp.eval_js(f"""(() => {{
                const box = document.querySelector('#messages-container');
                const view = box.getBoundingClientRect();
                let anchorId = '';
                let anchorOffset = 0;
                for (const row of box.querySelectorAll('[data-msg-id]')) {{
                    const rect = row.getBoundingClientRect();
                    if (rect.height && rect.bottom > view.top && rect.top < view.bottom) {{
                        anchorId = row.dataset.msgId;
                        anchorOffset = rect.top - view.top;
                        break;
                    }}
                }}
                return {{
                    rowCount: document.querySelectorAll('#message-list .msg-wrap').length,
                    hasOlderRow: Boolean(document.querySelector('[data-msg-id="msg_beta_sm_005"]')),
                    gap: box.scrollHeight - box.clientHeight - box.scrollTop,
                    anchorId,
                    anchorOffset,
                    inFlight: performance.getEntriesByType('resource')
                        .filter(e => e.name.includes('/api/threads/{beta_tid}?message_id=')).length,
                }};
            }})()""")
            self.assertEqual(before_release["inFlight"], 0, before_release)
            self.assertGreater(before_release["rowCount"], initial_rows, before_release)
            self.assertTrue(before_release["hasOlderRow"], before_release)
            self.assertGreater(before_release["gap"], 2000, before_release)
            self.assertTrue(before_release["anchorId"], before_release)
        finally:
            await self.cdp.send("Fetch.disable")

        # Let the delayed jump fetch finish and verify it does NOT yank the viewport back to tail_sent_id.
        await self.wait(
            f"performance.getEntriesByType('resource').some(e => e.name.includes('/api/threads/{beta_tid}?message_id='))"
        )
        await asyncio.sleep(0.45)
        after_abort = await self.cdp.eval_js(f"""(() => {{
            const box = document.querySelector('#messages-container');
            const view = box.getBoundingClientRect();
            const anchor = box.querySelector('[data-msg-id="' + {json.dumps(before_release["anchorId"])} + '"]');
            return {{
                rowCount: document.querySelectorAll('#message-list .msg-wrap').length,
                hasOlderRow: Boolean(document.querySelector('[data-msg-id="msg_beta_sm_005"]')),
                hasHighlight: Boolean(document.querySelector('.message-search-highlight')),
                gap: box.scrollHeight - box.clientHeight - box.scrollTop,
                anchorOffset: anchor ? anchor.getBoundingClientRect().top - view.top : null,
            }};
        }})()""")
        self.assertGreater(after_abort["rowCount"], initial_rows, after_abort)
        self.assertTrue(after_abort["hasOlderRow"], after_abort)
        self.assertFalse(after_abort["hasHighlight"], after_abort)
        self.assertGreater(after_abort["gap"], 2000, after_abort)
        self.assertIsNotNone(after_abort["anchorOffset"], after_abort)
        self.assertAlmostEqual(after_abort["anchorOffset"], before_release["anchorOffset"], delta=2.0)

    async def test_cross_project_jump_cached_load_earlier_and_streaming_pin_release(self):
        """Regression coverage for the two timeline.js edge cases:
        (A) clicking Load earlier while a localStorage-cached target thread is not yet loaded (!loadedThreads)
            aborts the pending jump fetch so late focusSearchMessage cannot hijack the viewport,
        (B) incremental streaming updates (tool + text delta) to an existing streaming message inside the
            2.4s pin window after jumping to a bottom target release pinToTarget and keep stickToBottom=true."""
        from datetime import datetime, timedelta, timezone

        alpha = self.new_project("Alpha")
        beta = self.new_project("Beta")
        alpha_id, beta_id = alpha["project"]["id"], beta["project"]["id"]
        alpha_tid, beta_tid = alpha["coordinator"]["id"], beta["coordinator"]["id"]

        start = datetime.now(timezone.utc) - timedelta(minutes=25)
        old_sent_id, old_req_id = "msg_edge_old_sent", "msg_edge_old_req"
        tail_sent_id, tail_req_id = "msg_edge_tail_sent", "msg_edge_tail_req"
        filler = "\n\n".join(f"Synthetic edge note paragraph {k}." for k in range(4))

        def peer_pair(sent_id: str, req_id: str):
            sent_peer = json.dumps({
                "kind": "ask", "state": "answered",
                "project_id": alpha_id, "thread_id": alpha_tid, "message_id": req_id,
                "from": "Beta", "to": "Alpha",
            })
            req_peer = json.dumps({
                "kind": "ask",
                "project_id": beta_id, "thread_id": beta_tid, "message_id": sent_id,
                "from": "Beta", "to": "Alpha",
            })
            return sent_peer, req_peer

        old_sent_peer, old_req_peer = peer_pair(old_sent_id, old_req_id)
        tail_sent_peer, tail_req_peer = peer_pair(tail_sent_id, tail_req_id)

        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            for i in range(56):
                ts = (start + timedelta(seconds=i * 5)).isoformat().replace("+00:00", "Z")
                if i == 6:
                    db.execute(
                        "INSERT INTO messages(id, thread_id, role, author_label, content, peer_json, status, created_at) "
                        "VALUES (?, ?, 'peer_sent', 'Alpha', ?, ?, 'done', ?)",
                        (old_sent_id, beta_tid, "Earlier synthetic edge question.", old_sent_peer, ts),
                    )
                    db.execute(
                        "INSERT INTO messages(id, thread_id, role, author_label, content, peer_json, status, created_at) "
                        "VALUES (?, ?, 'peer_request', 'Beta', ?, ?, 'done', ?)",
                        (old_req_id, alpha_tid, "Earlier synthetic edge question.", old_req_peer, ts),
                    )
                elif i == 55:
                    db.execute(
                        "INSERT INTO messages(id, thread_id, role, author_label, content, peer_json, status, created_at) "
                        "VALUES (?, ?, 'peer_sent', 'Alpha', ?, ?, 'done', ?)",
                        (tail_sent_id, beta_tid, "Bottom synthetic edge question.", tail_sent_peer, ts),
                    )
                    db.execute(
                        "INSERT INTO messages(id, thread_id, role, author_label, content, peer_json, status, created_at) "
                        "VALUES (?, ?, 'peer_request', 'Beta', ?, ?, 'done', ?)",
                        (tail_req_id, alpha_tid, "Bottom synthetic edge question.", tail_req_peer, ts),
                    )
                else:
                    role = "user" if i % 2 == 0 else "assistant"
                    db.execute(
                        "INSERT INTO messages(id, thread_id, role, content, status, created_at) "
                        "VALUES (?, ?, ?, ?, 'done', ?)",
                        (f"msg_beta_edge_{i:03d}", beta_tid, role, f"Synthetic edge entry {i}.\n\n{filler}", ts),
                    )

        # Scenario A: warm localStorage cache for Beta, then hard-reload onto Alpha so state.loadedThreads lacks Beta.
        await self.open(1440, 900, thread=beta_tid)
        await self.wait("document.querySelectorAll('#message-list .msg-wrap').length >= 40")
        await self.wait(f"Boolean(localStorage.getItem('terrace_cache_{beta_tid}'))")

        await self.open(1440, 900, thread=alpha_tid)
        await self.wait(f"location.hash === '#thread/{alpha_tid}' && q('[data-msg-id=\"{old_req_id}\"] .peer-exchange-link')")
        await self.cdp.reload()
        await self.wait(f"location.hash === '#thread/{alpha_tid}' && q('[data-msg-id=\"{old_req_id}\"] .peer-exchange-link')")
        await self.cdp.eval_js("performance.clearResourceTimings()")
        await self.cdp.send("Fetch.enable", {"patterns": [{"urlPattern": f"*/api/threads/{beta_tid}?message_id=*"}]})
        try:
            await self.click(f'[data-msg-id="{old_req_id}"] .peer-exchange-link')
            await self.wait(
                f"location.hash === '#thread/{beta_tid}' && "
                "document.querySelectorAll('#message-list .msg-wrap').length >= 40 && "
                "q('#btn-load-earlier')?.checkVisibility()"
            )
            cached_rows = await self.cdp.eval_js("document.querySelectorAll('#message-list .msg-wrap').length")
            pre_click = await self.cdp.eval_js(f"""(async () => {{
                const {{ state, conversationPanes }} = await import('./static/app/state.js');
                const pane = conversationPanes.coordinator;
                return {{
                    scrollTop: document.querySelector('#messages-container').scrollTop,
                    inFlight: performance.getEntriesByType('resource')
                        .filter(e => e.name.includes('/api/threads/{beta_tid}?message_id=')).length,
                    betaLoaded: state.loadedThreads.has({json.dumps(beta_tid)}),
                    hasCachedMessages: pane.cachedMessages !== null,
                    searchPending: Boolean(pane.messageSearch?.pending),
                }};
            }})()""")
            self.assertLessEqual(pre_click["scrollTop"], 5, pre_click)
            self.assertEqual(pre_click["inFlight"], 0, pre_click)
            self.assertFalse(pre_click["betaLoaded"], pre_click)
            self.assertTrue(pre_click["hasCachedMessages"], pre_click)
            self.assertTrue(pre_click["searchPending"], pre_click)
            # Click Load earlier directly WITHOUT wheeling while Beta is only localStorage-cached.
            await self.click("#btn-load-earlier")
            await asyncio.sleep(0.15)
            post_click = await self.cdp.eval_js(f"""(async () => {{
                const {{ conversationPanes }} = await import('./static/app/state.js');
                const pane = conversationPanes.coordinator;
                const resources = performance.getEntriesByType('resource');
                return {{
                    inFlight: resources.filter(e => e.name.includes('/api/threads/{beta_tid}?message_id=')).length,
                    beforeReqCount: resources.filter(e => e.name.includes('/api/threads/{beta_tid}/messages?before=')).length,
                    searchAborted: pane.messageSearch?.aborted === true,
                    searchPending: pane.messageSearch?.pending === true,
                    pendingOlderAutoLoad: pane.pendingOlderAutoLoad === true,
                }};
            }})()""")
            self.assertEqual(post_click["inFlight"], 0, post_click)
            self.assertEqual(post_click["beforeReqCount"], 0, post_click)
            self.assertTrue(post_click["searchAborted"], post_click)
            self.assertFalse(post_click["searchPending"], post_click)
            self.assertTrue(post_click["pendingOlderAutoLoad"], post_click)
        finally:
            await self.cdp.send("Fetch.disable")

        await self.wait(
            f"performance.getEntriesByType('resource').some(e => e.name.includes('/api/threads/{beta_tid}?message_id='))"
        )
        await self.wait(f"document.querySelectorAll('#message-list .msg-wrap').length > {cached_rows}")
        await asyncio.sleep(0.4)
        after_manual_load = await self.cdp.eval_js(f"""(() => {{
            const box = document.querySelector('#messages-container');
            return {{
                rowCount: document.querySelectorAll('#message-list .msg-wrap').length,
                hasOlderRow: Boolean(document.querySelector('[data-msg-id="msg_beta_edge_005"]')),
                hasSearchSeparator: Boolean(document.querySelector('.message-search-separator')),
                hasHighlight: Boolean(document.querySelector('.message-search-highlight')),
                loadedViaPagination: performance.getEntriesByType('resource')
                    .some(e => e.name.includes('/api/threads/{beta_tid}/messages?before=')),
                gap: box.scrollHeight - box.clientHeight - box.scrollTop,
            }};
        }})()""")
        self.assertGreater(after_manual_load["rowCount"], cached_rows, after_manual_load)
        self.assertTrue(after_manual_load["hasOlderRow"], after_manual_load)
        self.assertFalse(after_manual_load["hasSearchSeparator"], after_manual_load)
        self.assertFalse(after_manual_load["hasHighlight"], after_manual_load)
        self.assertTrue(after_manual_load["loadedViaPagination"], after_manual_load)
        self.assertGreater(after_manual_load["gap"], 2000, after_manual_load)

        # Scenario B: jump to bottom target while an existing streaming assistant message sits at the tail,
        # then stream tool + multi-paragraph text deltas INSIDE the 2.4s pin window.
        await self.click(f'[data-msg-id="{tail_sent_id}"] .peer-exchange-link')
        await self.wait(f"location.hash === '#thread/{alpha_tid}' && q('[data-msg-id=\"{tail_req_id}\"] .peer-exchange-link')")

        streamed_delta = "\n\n" + "\n\n".join(f"Streamed delta paragraph {k}." for k in range(25))
        final_reply = "Live fixture is streaming." + streamed_delta + "\n\nFinal streaming line."
        gap_expr = "(() => { const b = document.querySelector('#messages-container'); return b.scrollHeight - b.clientHeight - b.scrollTop; })()"
        tool_events_path = self.root / "tool-events.json"
        hold_tools_path = self.root / "hold-tool-completion"
        complete_tools_path = self.root / "complete-tools"
        try:
            complete_tools_path.unlink(missing_ok=True)
            tool_events_path.write_text(json.dumps([
                {
                    "step_type": "tool", "step_index": 1, "state": "DONE",
                    "tool_name": "read_file", "tool_info": {"parameters": {"Path": "docs/guide.md"}},
                },
                {
                    "step_type": "agent_response", "text_delta": streamed_delta,
                },
            ]))
            hold_tools_path.touch()
            self.set_reply(final_reply, hold=True)
            self.api(f"/api/threads/{beta_tid}/messages", "POST", {"content": "Start a held streaming turn."})
            # Wait until Beta has the active streaming assistant row with its initial 1-line text.
            deadline = time.monotonic() + 15
            while time.monotonic() < deadline:
                msgs = self.api(f"/api/threads/{beta_tid}")["messages"]
                if any(m["role"] == "assistant" and m["status"] == "streaming" and "Live fixture is streaming." in m.get("content", "") for m in msgs):
                    break
                await asyncio.sleep(0.05)
            else:
                self.fail("Streaming assistant message never started in Beta")

            # Jump from Alpha to tail_sent_id (near the bottom of Beta, right above the 1-line streaming reply).
            await self.click(f'[data-msg-id="{tail_req_id}"] .peer-exchange-link')
            await self.wait(
                f"location.hash === '#thread/{beta_tid}' && "
                f"q('[data-msg-id=\"{tail_sent_id}\"].message-search-highlight') && "
                "q('.msg-wrap.is-streaming')"
            )
            # Confirm focusSearchMessage has landed and activated pinToTarget before streaming deltas arrive.
            deadline = time.monotonic() + 5
            pre_stream = None
            while time.monotonic() < deadline:
                pre_stream = await self.cdp.eval_js("""(async () => {
                    const { conversationPanes } = await import('./static/app/state.js');
                    const pane = conversationPanes.coordinator;
                    const box = document.querySelector('#messages-container');
                    return {
                        gap: box.scrollHeight - box.clientHeight - box.scrollTop,
                        scrollHeight: box.scrollHeight,
                        pinToTarget: pane.messageSearch?.pinToTarget === true,
                        pending: pane.messageSearch?.pending === true,
                        stickToBottom: pane.stickToBottom === true,
                    };
                })()""")
                if pre_stream["pinToTarget"] and not pre_stream["pending"]:
                    break
                await asyncio.sleep(0.02)
            self.assertTrue(pre_stream["pinToTarget"], pre_stream)
            self.assertFalse(pre_stream["pending"], pre_stream)
            self.assertTrue(pre_stream["stickToBottom"], pre_stream)
            self.assertLessEqual(pre_stream["gap"], 1, pre_stream)
            before_height = pre_stream["scrollHeight"]

            # Release tool + huge text_delta while still INSIDE the 2.4s highlight/pin window and while still streaming.
            (self.root / "release").touch()
            await self.wait("q('#message-list').innerText.includes('Streamed delta paragraph 24.')")
            await asyncio.sleep(0.15)
            mid_stream = await self.cdp.eval_js(f"""(async () => {{
                const {{ conversationPanes }} = await import('./static/app/state.js');
                const pane = conversationPanes.coordinator;
                const box = document.querySelector('#messages-container');
                return {{
                    gap: box.scrollHeight - box.clientHeight - box.scrollTop,
                    growth: box.scrollHeight - {before_height},
                    stillStreaming: Boolean(document.querySelector('.msg-wrap.is-streaming')),
                    stillHighlighted: Boolean(document.querySelector('[data-msg-id="{tail_sent_id}"].message-search-highlight')),
                    hasActivityFold: Boolean(document.querySelector('.msg-wrap.is-streaming .activity-fold')),
                    pinToTarget: pane.messageSearch?.pinToTarget === true,
                    stickToBottom: pane.stickToBottom === true,
                }};
            }})()""")
            self.assertGreater(mid_stream["growth"], 600, mid_stream)
            self.assertTrue(mid_stream["stillStreaming"], mid_stream)
            self.assertTrue(mid_stream["stillHighlighted"], mid_stream)
            self.assertTrue(mid_stream["hasActivityFold"], mid_stream)
            self.assertFalse(mid_stream["pinToTarget"], mid_stream)
            self.assertTrue(mid_stream["stickToBottom"], mid_stream)
            self.assertLessEqual(mid_stream["gap"], 1, mid_stream)

            # Complete the turn and verify viewport remains locked to the bottom (stickToBottom stayed true).
            complete_tools_path.touch()
            await self.wait("q('#message-list').innerText.includes('Final streaming line.') && !q('#btn-stop').checkVisibility()")
            await asyncio.sleep(0.25)
            self.assertLessEqual(await self.cdp.eval_js(gap_expr), 1)
        finally:
            (self.root / "release").touch()
            complete_tools_path.touch()
            tool_events_path.unlink(missing_ok=True)
            hold_tools_path.unlink(missing_ok=True)
            complete_tools_path.unlink(missing_ok=True)

    async def test_mobile_coordinator_header_tracks_project_and_thread(self):
        first = self.new_project("Alpine")
        second = self.new_project("Birch")
        a, b = [p["coordinator"]["id"] for p in (first, second)]
        first_id, second_id = [p["project"]["id"] for p in (first, second)]
        self.api(f"/api/projects/{first_id}", "PATCH", {"pinned": True})
        worker = self.api(f"/api/projects/{first_id}/threads", "POST", {
            "title": "Header worker", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        await self.open(390, 844, mobile=True, thread=a)
        title = "#active-project-title"

        async def assert_project_name(name, thread, *, clipped=False, role="Coord"):
            await self.wait(f"""location.hash === '#thread/{thread}' && !q('#sidebar.open') &&
                q('{title}')?.checkVisibility() && q('{title}').textContent === {json.dumps(name)} &&
                q('#active-role-badge').textContent === {json.dumps(role)}""")
            metrics = await self.cdp.eval_js(f"""(() => {{
                const title = document.querySelector('{title}');
                const rect = selector => document.querySelector(selector).getBoundingClientRect();
                const header = rect('.chat-header');
                const name = rect('{title}');
                const burger = rect('#btn-toggle-sidebar');
                const role = rect('#active-role-badge');
                const actions = rect('.chat-header-right');
                const openFileBtn = rect('#btn-open-file');
                const moreBtn = rect('#btn-header-more');
                const mid = r => r.y + r.height / 2;
                return {{
                    tooltip: title.title,
                    clipped: title.scrollWidth > title.clientWidth,
                    ellipsis: getComputedStyle(title).textOverflow,
                    singleRowHeight: Math.round(header.height) === 46,
                    aligned: burger.right <= name.left && name.right <= role.left
                        && role.right <= actions.left && openFileBtn.right <= moreBtn.left
                        && Math.abs(mid(burger) - mid(name)) <= 3
                        && Math.abs(mid(burger) - mid(role)) <= 3
                        && Math.abs(mid(burger) - mid(openFileBtn)) <= 1
                        && Math.abs(mid(burger) - mid(moreBtn)) <= 1,
                    inViewport: name.width > 0 && name.height > 0 && name.top >= 0
                        && openFileBtn.width >= 36 && moreBtn.width >= 36 && moreBtn.right <= innerWidth && name.bottom <= innerHeight,
                    headings: [...document.querySelectorAll('.chat-header h1')].filter(el => el.checkVisibility()).length,
                }};
            }})()""")
            self.assertEqual(metrics, {
                "tooltip": name, "clipped": clipped, "ellipsis": "ellipsis",
                "singleRowHeight": True, "aligned": True, "inViewport": True, "headings": 1,
            })
            await self.assert_swipe_layout(390, 844)

        await assert_project_name("Alpine", a)
        await self.open_phone_sidebar()
        await self.click("#btn-project-switcher", touch=True)
        await self.click(f"[data-project-id='{second_id}'] .project-switcher-option", touch=True)
        await assert_project_name("Birch", b)
        await self.open_phone_sidebar()
        await self.click(f"[data-project-id='{first_id}'] .pinned-project-select", touch=True)
        await assert_project_name("Alpine", a)

        # A rename event updates the header before the background project list refresh returns.
        await self.cdp.eval_js("""(() => {
            const fetchProjects = window.fetch.bind(window);
            const gate = new Promise(resolve => window.resumeProjectList = resolve);
            window.fetch = async (url, ...args) => {
                if (url === '/api/projects') await gate;
                return fetchProjects(url, ...args);
            };
        })()""")
        renamed = "Release <R&D> " + "W" * 64
        self.api(f"/api/projects/{first_id}", "PATCH", {"name": renamed, "description":"Release engineering"})
        await assert_project_name(renamed, a, clipped=True)
        await self.cdp.eval_js("window.resumeProjectList()")

        await self.open_phone_sidebar()
        await self.open_project_page_popup(first_id, touch=True)
        await self.click("#pp-tab-btn-settings", touch=True)
        await self.wait(f"q('#pp-name').checkVisibility() && q('#pp-name').value === {json.dumps(renamed)}")
        await self.wait("q('#pp-desc').value === 'Release engineering'")
        # Concurrent project changes survive an unrelated name edit.
        self.api(f"/api/projects/{first_id}", "PATCH", {"check_cmd": "test -f README.md", "description": "Release planning"})
        await self.fill("#pp-name", "Alpine Workshop")
        await self.wait("q('#pp-name').value === 'Alpine Workshop'")
        await self.click("#btn-pp-save-project", touch=True)
        await self.wait("q('#project-page-title').textContent === 'Alpine Workshop'")
        await self.close_project_page_popup(touch=True)
        await assert_project_name("Alpine Workshop", a)
        saved_project = self.api(f"/api/projects/{first_id}")["project"]
        self.assertEqual(saved_project["check_cmd"], "test -f README.md")
        self.assertEqual(saved_project["description"], "Release planning")

        async def open_worker():
            await self.open_phone_sidebar()
            await self.click(f"#worker-list [data-thread-id='{worker}']", touch=True)
            await self.wait(f"""location.hash === '#thread/{worker}' &&
                q('#active-thread-title').textContent === 'Header worker' &&
                q('#active-thread-title').checkVisibility() && !q('{title}').checkVisibility() &&
                q('#btn-return-coordinator').checkVisibility() && !q('#sidebar.open')""")
            # Removing .open starts the slide-out. Wait for the sidebar to
            # leave the viewport before sending a gesture to the main pane.
            await self.wait("q('#sidebar').getBoundingClientRect().right <= 0")
            await self.assert_swipe_layout(390, 844)

        await open_worker()
        await self.click("#btn-return-coordinator", touch=True)
        await assert_project_name("Alpine Workshop", a)
        await open_worker()
        await self.swipe((135, 280), (200, 280), (269, 280))
        await assert_project_name("Alpine Workshop", a)
        await open_worker()
        await self.press("k", 75, modifiers=2)
        await self.click(f"#quickjump-list [data-thread-id='{a}']", touch=True)
        await assert_project_name("Alpine Workshop", a)

        await self.open_phone_sidebar()
        await self.toggle_language(touch=True)
        await self.wait("document.documentElement.lang === 'zh-CN'")
        await self.click("#btn-close-sidebar", touch=True)
        await assert_project_name("Alpine Workshop", a, role="协调者")

        for width, height, mobile in ((820, 1180, True), (1440, 900, False)):
            with self.subTest(viewport=(width, height)):
                await self.cdp.set_viewport(width, height, mobile=mobile)
                await self.wait(f"""innerWidth === {width} &&
                    q('#project-switcher-name').textContent === 'Alpine Workshop' &&
                    q('#project-switcher-name').checkVisibility() && !q('{title}').checkVisibility() &&
                    q('#active-thread-title').checkVisibility() && q('#active-thread-title').textContent === '协调者' &&
                    q('#btn-open-file').checkVisibility() && q('#btn-header-more').checkVisibility()""")
                await self.assert_swipe_layout(width, height)

    async def test_mobile_swipe_navigation(self):
        await self.open(390, 844, mobile=True)
        await self.visible("#empty-state")
        await self.swipe((105, 280), (112, 280), (118, 281), (125, 281), (155, 281), (230, 282))
        await self.visible("#sidebar-backdrop.open")
        await self.swipe((350, 280), (300, 281), (220, 282))
        await self.wait("!q('#sidebar-backdrop').checkVisibility()")

        project = self.new_project("Swipe navigation")
        cid = project["coordinator"]["id"]
        wid = self.api(f"/api/projects/{project['project']['id']}/threads", "POST", {
            "title": "Swipe worker", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        await self.cdp.reload()
        await self.wait(f"location.hash === '#thread/{cid}'")
        await self.swipe((135, 280), (205, 280), (260, 280))
        await self.visible("#sidebar-backdrop.open")
        await self.assert_swipe_layout(390, 844)
        await self.click(f'.thread-item[data-thread-id="{wid}"]', touch=True)
        await self.wait(f"location.hash === '#thread/{wid}' && q('#btn-return-coordinator').checkVisibility()")
        await self.fill("#composer-input", "Keep this worker draft")
        await self.cdp.eval_js("document.activeElement.blur()")

        # Right drawer was removed: swiping left on main pane does not open any drawer.
        await self.swipe((285, 280), (217, 280), (155, 280))
        await self.wait("!q('#drawer') && !q('#sidebar-backdrop').checkVisibility()")
        await self.assert_swipe_layout(390, 844)

        await self.swipe((135, 280), (200, 280), (269, 280))
        await self.wait(f"location.hash === '#thread/{cid}' && val('#composer-input') === ''")
        await self.cdp.eval_js("history.back()")
        await self.wait(f"location.hash === '#thread/{wid}' && val('#composer-input') === 'Keep this worker draft'")
        await self.swipe((135, 280), (200, 280), (269, 280))
        await self.wait(f"location.hash === '#thread/{cid}'")

        await self.swipe((135, 280), (200, 280), (269, 280))
        await self.visible("#sidebar-backdrop.open")
        await self.swipe((190, 280), (138, 280), (65, 280))
        await self.wait("!q('#sidebar-backdrop').checkVisibility()")
        await self.assert_swipe_layout(390, 844)

        # Simulate an older workspace with a worker but no Coordinator.
        with closing(sqlite3.connect(self.data / "projects.db")) as database, database:
            database.execute("DELETE FROM threads WHERE id = ?", (cid,))
        await self.cdp.eval_js(f"history.replaceState(history.state, '', '#thread/{wid}')")
        await self.cdp.reload()
        await self.wait(f"location.hash === '#thread/{wid}' && q('#composer-wrap').checkVisibility()")
        await self.wait("!q('#btn-return-coordinator').checkVisibility()")
        await self.swipe((135, 280), (200, 280), (269, 280))
        await self.wait(f"q('#sidebar-backdrop').checkVisibility() && location.hash === '#thread/{wid}'")

    async def test_mobile_swipe_conflicts_and_cancellation(self):
        project = self.new_project("Swipe guard")
        cid = project["coordinator"]["id"]
        async with self.websocket() as observer:
            self.set_reply("```text\n" + ("wide code " * 100) + "\n```\n\n" + "Scroll fixture.\n\n" * 40)
            self.api(f"/api/threads/{cid}/messages", "POST", {"content": "Show swipe fixtures"})
            await self.event(observer, "message.done", lambda data: data["thread_id"] == cid)
        await self.open(390, 844, mobile=True, thread=cid)
        await self.visible(".md-body pre")
        closed = "!q('#sidebar-backdrop').checkVisibility()"
        await self.scroll_chat_to(0)
        await self.swipe((140, 270), (156, 235), (231, 195), (295, 190))
        await self.wait(f"q('#messages-container').scrollTop > 0 && {closed}")

        await self.cdp.eval_js("document.querySelector('.md-body pre code').style.whiteSpace = 'pre'")
        x, y = await self.point_inside(".md-body pre")
        self.assertTrue(await self.cdp.eval_js("""(() => {
            const pre = document.querySelector('.md-body pre');
            return pre.scrollWidth > pre.clientWidth + 2;
        })()"""))
        await self.swipe((x, y), (x - 45, y), (x - 125, y))
        await self.wait("q('.md-body pre').scrollLeft > 0")
        await self.wait(closed)

        x, y = await self.point_inside("#composer-input")
        await self.swipe((x, y), (x + 52, y), (x + 120, y))
        await self.wait(closed)

        await self.cdp.eval_js("""(() => {
            const range = document.createRange();
            range.selectNodeContents(document.querySelector('.md-body p'));
            getSelection().removeAllRanges();
            getSelection().addRange(range);
        })()""")
        self.assertTrue(await self.cdp.eval_js("Boolean(getSelection().toString())"))
        await self.swipe((135, 210), (200, 210), (265, 210))
        await self.wait(closed)
        await self.cdp.eval_js("getSelection().removeAllRanges()")

        # Open the file picker via Ctrl+P shortcut to test modal swipe blocking.
        await self.press("p", 80, modifiers=2)
        await self.visible("#modal-open-file")
        await self.swipe((140, 280), (202, 280), (265, 280))
        await self.wait(f"q('#modal-open-file').checkVisibility() && {closed}")
        await self.click("#modal-open-file .modal-close", touch=True)

        await self.fill("#composer-input", "/")
        await self.visible("#composer-slash-menu")
        await self.swipe((135, 210), (200, 210), (265, 210))
        await self.wait(closed)
        await self.fill("#composer-input", "")
        await self.cdp.eval_js("document.activeElement.blur()")
        await self.click("#btn-toggle-sidebar", touch=True)
        await self.click("#btn-project-switcher", touch=True)
        await self.visible("#project-switcher-popover")
        await self.swipe((350, 300), (300, 300), (220, 300))
        await self.wait("q('#sidebar-backdrop').checkVisibility() && q('#project-switcher-popover').checkVisibility()")
        await self.press("Escape", 27)
        await self.click("#btn-close-sidebar", touch=True)
        await self.wait(closed)
        # Start on ordinary text so the intentionally wide code block cannot
        # intercept these tests for the swipe hint and gesture cancellation.
        swipe_x, swipe_y = await self.point_inside(".md-body p")

        def swipe_point(dx=0, dy=0):
            return (swipe_x + dx, swipe_y + dy)

        await self.touch("Start", swipe_point())
        await self.touch("Move", swipe_point(30))
        await self.wait("q('#swipe-hint').checkVisibility() && q('#swipe-hint').textContent.includes('Menu')")
        await self.touch("Cancel")
        await self.wait(f"!q('#swipe-hint').checkVisibility() && {closed}")

        await self.touch("Start", swipe_point())
        await self.touch("Move", swipe_point(30))
        await self.visible("#swipe-hint")
        await self.touch("Start", swipe_point(30), swipe_point(75, 50))
        await self.touch("Move", swipe_point(135), swipe_point(170, 50))
        await self.touch("End")
        await self.wait(f"!q('#swipe-hint').checkVisibility() && {closed}")

        await self.cdp.eval_js("window.TerraceI18n.setLang('zh')")
        await self.cdp.send("Emulation.setEmulatedMedia", {
            "features": [{"name": "prefers-reduced-motion", "value": "reduce"}],
        })
        now = time.time()
        await self.touch("Start", swipe_point(), timestamp=now)
        await self.touch("Move", swipe_point(30), timestamp=now + .20)
        await self.wait("""q('#swipe-hint').checkVisibility() && q('#swipe-hint').textContent.includes('菜单') &&
            new DOMMatrix(getComputedStyle(q('#swipe-hint')).transform).a === 1""")
        await self.touch("Move", swipe_point(48), timestamp=now + .24)
        await self.touch("End", timestamp=now + .25)
        await self.wait(f"!q('#swipe-hint').checkVisibility() && {closed}")
        now = time.time()
        await self.touch("Start", swipe_point(), timestamp=now)
        await self.touch("Move", swipe_point(48), timestamp=now + .05)
        await self.touch("End", timestamp=now + .06)
        await self.visible("#sidebar-backdrop.open")
        await self.assert_swipe_layout(390, 844)

    async def test_ipad_portrait_sidebar_swipe(self):
        await self.check_ipad_sidebar_swipe(820, 1180)

    async def test_ipad_landscape_sidebar_swipe(self):
        await self.check_ipad_sidebar_swipe(1180, 820)

    async def check_ipad_sidebar_swipe(self, width, height):
        project = self.new_project("Release planning")
        cid = project["coordinator"]["id"]
        wid = self.api(f"/api/projects/{project['project']['id']}/threads", "POST", {
            "title": "Review draft", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        split = width >= 1024
        content = "The release checklist is ready for review.\n\n```sh\n" + "echo " + "release " * 30 + "\n```"
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.executemany(
                "INSERT INTO messages(id, thread_id, role, author_label, content, tool_calls_json, status, created_at) "
                "VALUES (?, ?, 'assistant', 'Assistant', ?, '[]', 'done', CURRENT_TIMESTAMP)",
                [("coord_msg", cid, content), ("worker_msg", wid, "Review complete.")],
            )
        await self.open(width, height, mobile=True, thread=wid if split else cid)
        block = "#coordinator-pane [data-message-id=coord_msg] .md-block"
        await self.visible(block)
        collapsed = "document.documentElement.dataset.sidebarCollapsed === '1'"
        no_reply = "!q('#composer-reply-bar').checkVisibility()"

        async def drag(selector, dx, hint=None, *, reply=False):
            x, y = await self.point_inside(selector)
            await self.touch("Start", (x, y))
            await self.touch("Move", (x + dx // 2, y))
            await self.touch("Move", (x + dx, y))
            if hint:
                direction = "left" if dx < 0 else "right"
                await self.wait(f"q('#swipe-hint[data-edge=left][data-direction={direction}]')?.checkVisibility() && "
                                f"q('#swipe-hint-label').textContent === '{hint}'")
            else:
                self.assertFalse(await self.cdp.eval_js("document.querySelector('#swipe-hint').checkVisibility()"))
            if reply:
                await self.wait("q('#block-swipe-indicator[data-ready=true]')?.checkVisibility()")
            await self.touch("End")

        if split:
            await drag("#conversation-splitter", -100)
            await self.wait(f"!({collapsed})")
            await drag("#worker-pane .md-block", -100)
            await self.wait(f"!({collapsed})")
        await drag(block, -100, "Close")
        await self.wait(f"{collapsed} && {no_reply} && localStorage.getItem('terrace_sidebar_collapsed') === '1' && "
                        "q('#btn-expand-sidebar').getAttribute('aria-expanded') === 'false'")
        if split:
            await drag("#worker-pane .md-block", 100)
            await self.wait(collapsed)
            await drag("#worker-pane .md-block", -100, reply=True)
            await self.wait(f"{no_reply} && q('#worker-pane .composer-reply-excerpt')?.innerText.includes('Review complete')")
            await self.click("#worker-pane .composer-reply-cancel", touch=True)
            await self.wait("!q('#worker-pane .composer-reply-bar').checkVisibility()")
        await drag(block, -100, reply=True)
        await self.wait("q('#composer-reply-bar').checkVisibility() && "
                        "q('#composer-reply-bar .composer-reply-excerpt').textContent.includes('release checklist')")
        await self.click("#composer-reply-bar .composer-reply-cancel", touch=True)
        await self.wait(no_reply)
        await drag(block, 100, "Menu")
        await self.wait(f"!({collapsed}) && localStorage.getItem('terrace_sidebar_collapsed') === '0'")
        await drag("#sidebar", -100, "Close")
        await self.wait(collapsed)
        await self.assert_swipe_layout(width, height)
        if not split:
            await self.click("#btn-toggle-notes", touch=True)
            await self.wait("q('#app').classList.contains('is-notes-single')")
            await drag("#notes-pane-title", 100, "Back to chat")
            await self.wait(f"{collapsed} && !q('#app').classList.contains('is-notes-single')")
            await drag(block, 100, "Menu")
            await self.wait(f"!({collapsed})")
            await self.cdp.eval_js("document.querySelector('#coordinator-pane pre code').style.whiteSpace = 'pre'")
            await self.wait("q('#coordinator-pane pre').scrollWidth > q('#coordinator-pane pre').clientWidth + 2")
            await drag("#coordinator-pane pre", -100)
            await self.wait(f"!({collapsed}) && {no_reply} && q('#coordinator-pane pre').scrollLeft > 0")

    async def test_ipad_swipe_right_drawer_and_scrollable_diff(self):
        self.api("/api/fs/workspaces", "POST", {"path": "swipe-diff", "init_git": True})
        workspace = self.scan / "swipe-diff"
        file = workspace / "fixture.txt"
        file.write_text("Original line\n")
        self.git(workspace, "add", file.name)
        self.git(workspace, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-qm", "Add swipe fixture")
        file.write_text("Wide diff " + "x" * 180 + "\n")
        project = self.api("/api/projects", "POST", {"name": "Swipe diff", "workspace_path": str(workspace)})
        await self.open(820, 1180, mobile=True, thread=project["coordinator"]["id"])
        await self.visible("#composer-wrap")
        await self.cdp.set_viewport(760, 1180, mobile=True)
        await self.click("#btn-header-more", touch=True)
        await self.visible("#header-actions-menu.open")
        await self.cdp.set_viewport(820, 1180, mobile=True)
        await self.swipe((420, 280), (475, 280), (550, 280))
        await self.wait("!q('#sidebar').classList.contains('open') && !q('#drawer')")
        if not await self.cdp.eval_js("document.querySelector('#header-actions-menu').classList.contains('open')"):
            await self.click("#btn-header-more", touch=True)
            await self.visible("#header-actions-menu.open")
        await self.click("#btn-open-diff", touch=True)
        await self.visible("#modal-diff")
        await self.visible(".diff-line-add")
        # The default diff wraps. Exercise the guard with a line that really overflows.
        await self.cdp.eval_js("document.querySelector('.diff-line-add').style.whiteSpace = 'pre'")
        x, y = await self.point_inside(".diff-line-add")
        await self.cdp.eval_js("document.querySelector('#diff-viewer').scrollLeft = 160")
        await self.wait("q('#diff-viewer').scrollLeft === 160")
        await self.swipe((x, y), (x + 60, y), (x + 125, y))
        await self.wait("q('#diff-viewer').scrollLeft < 160 && q('#modal-diff').checkVisibility()")
        await self.assert_swipe_layout(820, 1180)
        # Let touch fling deceleration finish before tapping the modal close button.
        await self.cdp.eval_js("""new Promise(resolve => {
            const viewer = document.querySelector('#diff-viewer');
            let last = viewer.scrollLeft, steady = 0;
            const step = () => {
                if (viewer.scrollLeft === last) { if (++steady >= 3) return resolve(true); }
                else { last = viewer.scrollLeft; steady = 0; }
                requestAnimationFrame(step);
            };
            requestAnimationFrame(step);
        })""")
        await self.click("#modal-diff .modal-close", touch=True)
        await self.wait("!q('#modal-diff').checkVisibility()")
        await self.assert_swipe_layout(820, 1180)

    async def hold_resolve_response(self):
        # Let the real server publish thread.updated before the UI receives the POST result.
        await self.cdp.eval_js("""(() => {
            const original = window.fetch;
            window.fetch = async (url, options) => {
                const response = await original(url, options);
                if (String(url).endsWith('/resolve') && options?.method === 'POST') {
                    window.fetch = original;
                    await new Promise(resolve => window.releaseResolve = resolve);
                }
                return response;
            };
        })()""")

    async def test_manual_worker_resolve_after_socket_update(self):
        project = self.new_project("Planning")
        pid, coord = project["project"]["id"], project["coordinator"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Review draft", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        await self.open(thread=worker)
        pref = f"localStorage.getItem('terrace_last_worker_tid_{pid}')"
        await self.wait(f"{pref} === '{worker}'")
        position = await self.cdp.eval_js("history.state.terracePosition")
        await self.hold_resolve_response()
        await self.click("#worker-btn-resolve-thread")
        await self.wait("window.releaseResolve && q('#worker-btn-resolve-thread').textContent === 'Reopen'")
        await self.wait(f"location.hash === '#thread/{worker}' && q('#worker-pane').checkVisibility() && {pref} === null")
        await self.cdp.eval_js("window.releaseResolve()")
        closed = (f"location.hash === '#thread/{coord}' && !q('#worker-pane').checkVisibility() && "
                  f"history.state.terraceWorkerId === null && history.state.terracePosition === {position + 1} && "
                  f"localStorage.getItem('terrace_last_tid_{pid}') === '{coord}' && {pref} === ''")
        await self.wait(f"{closed} && document.activeElement === q('#composer-input')")
        await self.cdp.eval_js("history.back()")
        await self.wait(f"location.hash === '#thread/{worker}' && q('#worker-btn-resolve-thread').checkVisibility() && "
                        "q('#worker-btn-resolve-thread').textContent === 'Reopen'")
        await self.cdp.eval_js("history.forward()")
        await self.wait(closed)

    async def test_external_resolve_reopen_and_navigation_during_manual_resolve(self):
        project = self.new_project("Editing")
        pid = project["project"]["id"]
        worker, other = [self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": title, "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"] for title in ("First draft", "Second draft")]
        await self.open(thread=worker)
        self.api(f"/api/threads/{worker}/resolve", "POST")
        await self.wait("q('#worker-btn-resolve-thread').textContent === 'Reopen' && "
                        f"location.hash === '#thread/{worker}' && q('#worker-pane').checkVisibility()")
        await self.click("#worker-btn-resolve-thread")
        await self.wait("q('#toast-container').textContent.includes('Reopened') && "
                        "q('#worker-btn-resolve-thread').textContent === 'Resolve' && q('#worker-pane').checkVisibility()")
        await self.hold_resolve_response()
        await self.fill("#worker-composer-input", "/resolve")
        await self.press("Enter", 13)
        await self.wait("window.releaseResolve && q('#worker-btn-resolve-thread').textContent === 'Reopen'")
        await self.click(f'#worker-list [data-thread-id="{other}"]')
        await self.wait(f"location.hash === '#thread/{other}'")
        await self.cdp.eval_js("window.releaseResolve()")
        await self.wait("""q('#toast-container').textContent.includes('Resolved "First draft"')""")
        await self.wait(f"location.hash === '#thread/{other}' && history.state.terraceWorkerId === '{other}' && "
                        f"localStorage.getItem('terrace_last_worker_tid_{pid}') === '{other}' && "
                        "q('#worker-pane').checkVisibility() && q('#worker-active-thread-title').textContent === 'Second draft'")

    async def test_resolve_done_before_socket_update(self):
        project = self.new_project("Delivery")
        pid, coord = project["project"]["id"], project["coordinator"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Check delivery", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        self.api(f"/api/threads/{worker}", "PATCH", {"status": "done"})
        await self.open(thread=worker)
        # Hold all frames in order so the real server sequence stays contiguous.
        await self.cdp.eval_js("""import('./static/app/state.js').then(({state}) => {
            const ws = state.ws, receive = ws.onmessage, pending = [];
            ws.onmessage = event => pending.push(event);
            window.releaseFrames = () => {
                ws.onmessage = receive;
                pending.forEach(receive);
            };
        })""")
        await self.click("#btn-resolve-done")
        closed = (f"location.hash === '#thread/{coord}' && history.state.terraceWorkerId === null && "
                  f"localStorage.getItem('terrace_last_worker_tid_{pid}') === '' && "
                  "!q('#worker-pane').checkVisibility() && document.activeElement === q('#composer-input')")
        await self.wait(closed)
        await self.cdp.eval_js("window.releaseFrames()")
        await self.wait(f"""q('#resolved-list [data-thread-id="{worker}"]') && {closed}""")

    async def test_mobile_manual_resolve_returns_to_worker_owner(self):
        project = self.new_project("Review")
        pid = project["project"]["id"]
        peer = self.api(f"/api/projects/{pid}/coordinators", "POST", {"title": "Editing"})["thread"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Review copy", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.execute("UPDATE threads SET parent_thread_id=? WHERE id=?", (peer, worker))
        await self.open(390, 844, mobile=True, thread=worker)
        pref = f"localStorage.getItem('terrace_last_worker_tid_{pid}:{peer}')"
        await self.wait(f"{pref} === '{worker}' && q('#app').dataset.singleWorker === 'true'")
        await self.click("#btn-resolve-thread", touch=True)
        returned = (f"location.hash === '#thread/{peer}' && {pref} === '' && history.state.terraceWorkerId === null && "
                    "q('#active-thread-title').textContent === 'Editing' && !q('#worker-pane').checkVisibility()")
        await self.wait(returned)

        self.api(f"/api/threads/{worker}/reopen", "POST")
        self.api(f"/api/threads/{worker}", "PATCH", {"status": "done"})
        await self.open_phone_sidebar()
        await self.click(f'#worker-list [data-thread-id="{worker}"]', touch=True)
        await self.wait(f"{pref} === '{worker}' && !q('#sidebar.open')")
        await self.fill("#composer-input", "/resolve-done")
        await self.press("Enter", 13)
        await self.wait(returned)

    async def test_desktop_split_conversations(self):
        project = self.new_project("Split conversations")
        coord = project["coordinator"]["id"]
        pid = project["project"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Review release notes", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        other = self.new_project("Second project")
        other_pid = other["project"]["id"]
        other_worker = self.api(f"/api/projects/{other_pid}/threads", "POST", {
            "title": "Check translations", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        coord_reply = f"Open [Review release notes](thread://{worker}) when you are ready."
        self.set_reply(coord_reply + "\n\n" + ("Coordinator history.\n\n" * 70))
        self.api(f"/api/threads/{coord}/messages", "POST", {"content": "Prepare the release"})
        await self.open(thread=coord)
        await self.wait("q('#messages-container .thread-ref-link') && q('#coordinator-pane').checkVisibility()")
        await self.wait("!q('#worker-pane')?.checkVisibility()")
        initial = await self.cdp.eval_js("document.querySelector('#coordinator-pane').offsetWidth")

        scroll_state = await self.scroll_chat_to(105)
        self.assertGreater(scroll_state, 0)
        await self.click(f'#worker-list [data-thread-id="{worker}"]')
        await self.wait("q('#worker-pane').checkVisibility() && q('#worker-composer-input').checkVisibility()")
        await self.wait("q('#worker-pane').getBoundingClientRect().left >= q('#coordinator-pane').getBoundingClientRect().right - 2")
        await self.wait("q('#worker-pane').offsetWidth >= 360 && q('#coordinator-pane').offsetWidth >= 360")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#messages-container').scrollTop"), scroll_state)
        await self.assert_swipe_layout(1440, 900)
        await self.wait("new Set([...document.querySelectorAll('[id]')].map(node => node.id)).size === document.querySelectorAll('[id]').length")

        worker_reply = "Worker draft reviewed. The installation instructions are ready."
        worker_reply += "\n\n" + "Worker review detail.\n\n" * 45
        self.set_reply(worker_reply, hold=True, stream=True)
        await self.fill("#worker-composer-input", "Review the installation instructions")
        await self.click("#worker-btn-send")
        await self.wait("q('#worker-messages-container .msg-wrap.is-streaming .msg-bubble')?.textContent.includes('Worker draft reviewed')")
        (self.root / "release").touch()
        await self.wait("!q('#worker-messages-container .msg-wrap.is-streaming') && q('#worker-messages-container').textContent.includes('Worker draft reviewed')")
        await self.fill("#worker-composer-input", "Keep this worker draft")
        worker_scroll = await self.scroll_chat_to(105, "#worker-messages-container")
        self.assertGreater(worker_scroll, 0)

        self.set_reply("Coordinator noted the review.")
        await self.fill("#composer-input", "Record the review")
        await self.click("#btn-send")
        await self.wait("q('#messages-container').textContent.includes('Coordinator noted the review.')")
        self.assertEqual(await self.composer_value("#worker-composer-input"), "Keep this worker draft")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#worker-messages-container').scrollTop"), worker_scroll)
        await self.click("#worker-btn-runtime-picker")
        await self.visible("#worker-runtime-picker-menu")
        await self.press("Escape", 27)
        await self.wait("!q('#worker-runtime-picker-menu').checkVisibility()")
        await self.press("p", 80, 2)
        await self.visible("#modal-open-file")
        await self.press("Escape", 27)

        start = await self.point_inside("#conversation-splitter")
        width_before = await self.cdp.eval_js("document.querySelector('#coordinator-pane').offsetWidth")
        await self.cdp.send("Input.dispatchMouseEvent", {
            "type": "mousePressed", "button": "left", "buttons": 1, "clickCount": 1, "x": start[0], "y": start[1],
        })
        await self.cdp.send("Input.dispatchMouseEvent", {
            "type": "mouseMoved", "button": "left", "buttons": 1, "x": start[0] + 115, "y": start[1],
        })
        await self.cdp.send("Input.dispatchMouseEvent", {
            "type": "mouseReleased", "button": "left", "clickCount": 1, "x": start[0] + 115, "y": start[1],
        })
        await self.wait(f"q('#coordinator-pane').offsetWidth >= {width_before + 100}")
        await self.focus("#conversation-splitter")
        await self.press("Home", 36)
        await self.wait(f"Math.abs(q('#coordinator-pane').offsetWidth - {width_before}) <= 1")
        await self.focus("#worker-composer-input")
        # Desktop split view: Option A flush 44px headers (Open File & Diff live inside ⋯; Ctrl/⌘+P still works).
        self.assertEqual(await self.cdp.eval_js("""({
            coordHeaderH: Math.round(document.querySelector('#coordinator-pane .chat-header').getBoundingClientRect().height),
            workerHeaderH: Math.round(document.querySelector('#worker-pane .chat-header').getBoundingClientRect().height),
            coordOpenFileVisible: document.querySelector('#btn-open-file').checkVisibility(),
            workerOpenFileVisible: document.querySelector('#worker-btn-open-file').checkVisibility(),
            coordMoreVisible: document.querySelector('#btn-header-more').checkVisibility(),
            workerMoreVisible: document.querySelector('#worker-btn-header-more').checkVisibility(),
        })"""), {
            "coordHeaderH": 44, "workerHeaderH": 44,
            "coordOpenFileVisible": False, "workerOpenFileVisible": False,
            "coordMoreVisible": True, "workerMoreVisible": True,
        })
        await self.click("#worker-btn-header-more")
        await self.wait("q('#worker-header-actions-menu.open')?.checkVisibility() && q('#worker-btn-menu-open-file').checkVisibility() && q('#worker-btn-open-diff').checkVisibility()")
        await self.click("#worker-btn-menu-open-file")
        await self.wait("q('#modal-open-file').checkVisibility()")
        await self.press("Escape", 27)
        await self.wait("!q('#modal-open-file').checkVisibility() && document.activeElement === q('#worker-btn-header-more')")
        await self.click("#worker-btn-header-more")
        await self.visible("#worker-btn-open-diff")
        await self.click("#worker-btn-open-diff")
        await self.wait(f"q('#modal-diff').checkVisibility() && q('#diff-summary').dataset.threadId === '{worker}'")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#diff-scope-switcher').checkVisibility()"))
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#coordinator-pane').offsetWidth"), width_before)
        await self.assert_swipe_layout(1440, 900)
        await self.click("#modal-diff .modal-close")
        await self.wait("!q('#modal-diff').checkVisibility()")

        await self.focus("#worker-composer-input")
        await self.cdp.set_viewport(820, 1180, mobile=True)
        await self.wait("!q('#coordinator-pane').checkVisibility() && val('#worker-pane #composer-input') === 'Keep this worker draft'")
        await self.cdp.set_viewport(1024, 900, mobile=False)
        await self.wait("q('#coordinator-pane').offsetWidth >= 340 && q('#worker-pane').offsetWidth >= 340")
        await self.assert_swipe_layout(1024, 900)
        await self.cdp.set_viewport(1440, 900, mobile=False)
        await self.wait("q('#coordinator-pane').checkVisibility() && val('#worker-composer-input') === 'Keep this worker draft'")

        await self.click("#btn-close-worker-pane")
        await self.wait(f"location.hash === '#thread/{coord}' && !q('#worker-pane').checkVisibility()")
        await self.wait(f"q('#coordinator-pane').offsetWidth === {initial}")
        await self.scroll_chat_to(0)
        await self.click("#messages-container .thread-ref-link")
        await self.wait(f"location.hash === '#thread/{worker}' && q('#worker-pane').checkVisibility()")
        await self.cdp.eval_js("history.back()")
        await self.wait("!q('#worker-pane').checkVisibility()")
        await self.cdp.eval_js("history.forward()")
        await self.wait(f"location.hash === '#thread/{worker}' && q('#worker-pane').checkVisibility()")

        await self.click(f'#coordinator-slot [data-thread-id="{coord}"]')
        await self.wait(f"location.hash === '#thread/{coord}' && q('#worker-pane').checkVisibility()")
        await self.click("#btn-close-worker-pane")
        await self.wait("!q('#worker-pane').checkVisibility()")
        await self.cdp.eval_js("history.back()")
        await self.wait(f"location.hash === '#thread/{coord}' && q('#worker-pane').checkVisibility()")
        await self.cdp.eval_js("history.forward()")
        await self.wait("!q('#worker-pane').checkVisibility()")

        await self.click("#btn-project-switcher")
        await self.click(f'.project-switcher-row[data-project-id="{other_pid}"] .project-switcher-option')
        await self.wait(
            f"location.hash === '#thread/{other['coordinator']['id']}' && q('#worker-pane').checkVisibility() && "
            "q('#worker-active-thread-title').textContent === 'Check translations'"
        )
        await self.cdp.eval_js(f"location.hash = '#thread/{worker}'")
        await self.wait("q('#worker-active-thread-title').textContent === 'Review release notes' && q('#project-switcher-name').textContent === 'Split conversations'")
        await self.cdp.send("Page.navigate", {"url": self.browser_base + f"/#thread/{other_worker}"})
        await self.wait("q('#worker-active-thread-title').textContent === 'Check translations' && q('#project-switcher-name').textContent === 'Second project'")

    async def test_desktop_project_switch_preserves_worker_pane(self):
        project_a = self.new_project("Project A")
        project_b = self.new_project("Project B")
        project_c = self.new_project("Project C")
        project_d = self.new_project("Project D")
        pid_a, coord_a = project_a["project"]["id"], project_a["coordinator"]["id"]
        pid_b, coord_b = project_b["project"]["id"], project_b["coordinator"]["id"]
        pid_c, coord_c = project_c["project"]["id"], project_c["coordinator"]["id"]
        pid_d, coord_d = project_d["project"]["id"], project_d["coordinator"]["id"]

        worker_a1 = self.api(f"/api/projects/{pid_a}/threads", "POST", {
            "title": "Worker A1", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        worker_b1 = self.api(f"/api/projects/{pid_b}/threads", "POST", {
            "title": "Worker B1", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        self.api(f"/api/threads/{worker_b1}", "PATCH", {"status": "running"})
        worker_b2 = self.api(f"/api/projects/{pid_b}/threads", "POST", {
            "title": "Worker B2", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        worker_d1 = self.api(f"/api/projects/{pid_d}/threads", "POST", {
            "title": "Resolved D1", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        self.api(f"/api/threads/{worker_d1}/resolve", "POST")

        self.api(f"/api/projects/{pid_a}", "PATCH", {"pinned": True})
        self.api(f"/api/projects/{pid_b}", "PATCH", {"pinned": True})

        async def switch_via_switcher(project_id, *, touch=False):
            await self.click("#btn-project-switcher", touch=touch)
            await self.click(
                f'.project-switcher-row[data-project-id="{project_id}"] .project-switcher-option',
                touch=touch,
            )

        async def switch_via_pinned(project_id, *, touch=False):
            await self.click(
                f'#pinned-projects-list [data-project-id="{project_id}"] .pinned-project-select',
                touch=touch,
            )

        # Desktop 1440x900: open Project A with Worker A1 in split view.
        await self.open(1440, 900, mobile=False, thread=worker_a1)
        await self.wait(
            "q('#coordinator-pane').checkVisibility() && q('#worker-pane').checkVisibility() && "
            "q('#worker-active-thread-title').textContent === 'Worker A1'"
        )

        # Switch Project A -> Project B: keeps split view open with top active worker (B1).
        await switch_via_switcher(pid_b)
        await self.wait(
            f"location.hash === '#thread/{coord_b}' && q('#project-switcher-name').textContent === 'Project B' && "
            "q('#coordinator-pane').checkVisibility() && q('#worker-pane').checkVisibility() && "
            "q('#worker-active-thread-title').textContent === 'Worker B1'"
        )
        await self.assert_swipe_layout(1440, 900)

        # Select Worker B2, switch to Project A, then back to Project B -> restores A1 and B2 respectively.
        await self.click(f'#worker-list [data-thread-id="{worker_b2}"]')
        await self.wait(f"location.hash === '#thread/{worker_b2}' && q('#worker-active-thread-title').textContent === 'Worker B2'")
        await switch_via_pinned(pid_a)
        await self.wait(
            f"location.hash === '#thread/{coord_a}' && q('#project-switcher-name').textContent === 'Project A' && "
            "q('#worker-pane').checkVisibility() && q('#worker-active-thread-title').textContent === 'Worker A1'"
        )
        await switch_via_pinned(pid_b)
        await self.wait(
            f"location.hash === '#thread/{coord_b}' && q('#project-switcher-name').textContent === 'Project B' && "
            "q('#worker-pane').checkVisibility() && q('#worker-active-thread-title').textContent === 'Worker B2'"
        )

        # Switch to Project C (zero workers) -> cleanly shows single-pane Coordinator without errors.
        await switch_via_switcher(pid_c)
        await self.wait(
            f"location.hash === '#thread/{coord_c}' && q('#project-switcher-name').textContent === 'Project C' && "
            "q('#coordinator-pane').checkVisibility() && !q('#worker-pane').checkVisibility()"
        )
        await self.assert_swipe_layout(1440, 900)

        # Returning from zero-worker Project C to Project B restores Worker B2.
        await switch_via_pinned(pid_b)
        await self.wait(
            f"location.hash === '#thread/{coord_b}' && q('#worker-pane').checkVisibility() && "
            "q('#worker-active-thread-title').textContent === 'Worker B2'"
        )

        # Project D has only a resolved worker: single-pane by default, explicitly openable (with
        # resolved-section indicator when collapsed), and returning later does not reopen stale resolved threads.
        await switch_via_switcher(pid_d)
        await self.wait(
            f"location.hash === '#thread/{coord_d}' && q('#project-switcher-name').textContent === 'Project D' && "
            "!q('#worker-pane').checkVisibility()"
        )
        await self.click("#resolved-section summary")
        await self.wait(f"q('#resolved-section[open]') && q('#resolved-list [data-thread-id=\"{worker_d1}\"]')?.checkVisibility()")
        await self.click(f'#resolved-list [data-thread-id="{worker_d1}"]')
        await self.wait(
            "q('#worker-pane').checkVisibility() && q('#worker-active-thread-title').textContent === 'Resolved D1' && "
            "q('#resolved-section > summary').classList.contains('has-open-thread')"
        )
        await asyncio.sleep(0.25)
        await self.click("#resolved-section > summary")
        await self.wait("!q('#resolved-section').open && q('#resolved-section > summary').classList.contains('has-open-thread')")
        await switch_via_pinned(pid_b)
        await self.wait("q('#worker-pane').checkVisibility() && q('#worker-active-thread-title').textContent === 'Worker B2'")
        await switch_via_switcher(pid_d)
        await self.wait(
            f"location.hash === '#thread/{coord_d}' && !q('#worker-pane').checkVisibility() && "
            "!q('#resolved-section > summary').classList.contains('has-open-thread')"
        )
        # Explicitly reopening and closing the worker pane in Project D does not affect Project B's saved worker.
        await asyncio.sleep(0.25)
        await self.click("#resolved-section > summary")
        await self.wait(f"q('#resolved-section[open]') && q('#resolved-list [data-thread-id=\"{worker_d1}\"]')?.checkVisibility()")
        await self.click(f'#resolved-list [data-thread-id="{worker_d1}"]')
        await self.wait("q('#worker-pane').checkVisibility() && q('#worker-active-thread-title').textContent === 'Resolved D1'")
        await self.click("#btn-close-worker-pane")
        await self.wait("!q('#worker-pane').checkVisibility()")
        await switch_via_pinned(pid_b)
        await self.wait("q('#worker-pane').checkVisibility() && q('#worker-active-thread-title').textContent === 'Worker B2'")
        await switch_via_switcher(pid_d)
        await self.wait(f"location.hash === '#thread/{coord_d}' && !q('#worker-pane').checkVisibility()")

        # Mobile 390x844: switching projects still lands cleanly on Coordinator (not worker).
        await self.open(390, 844, mobile=True, thread=coord_a)
        await self.open_phone_sidebar()
        await switch_via_switcher(pid_b, touch=True)
        await self.wait(
            f"location.hash === '#thread/{coord_b}' && q('#coordinator-pane').checkVisibility() && "
            "!q('#worker-pane').checkVisibility() && q('#active-project-title').textContent === 'Project B'"
        )
        await self.assert_swipe_layout(390, 844)
        await self.open_phone_sidebar()
        await switch_via_pinned(pid_a, touch=True)
        await self.wait(
            f"location.hash === '#thread/{coord_a}' && q('#coordinator-pane').checkVisibility() && "
            "!q('#worker-pane').checkVisibility() && q('#active-project-title').textContent === 'Project A'"
        )
        await self.assert_swipe_layout(390, 844)

    async def test_desktop_closed_and_open_worker_across_projects(self):
        await self.check_closed_and_open_worker_across_projects(1440, 900, mobile=False)

    async def test_mobile_warm_return_from_resolved_worker_before_summary(self):
        project = self.new_project("Design")
        other = self.new_project("Review")
        pid, coord = project["project"]["id"], project["coordinator"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Finished design", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        self.api(f"/api/threads/{worker}/resolve", "POST")
        for item in (project, other):
            self.api(f"/api/projects/{item['project']['id']}", "PATCH", {"pinned": True})

        async def choose(item):
            await self.wait("getComputedStyle(q('#sidebar')).visibility === 'hidden'")
            await self.open_phone_sidebar()
            await self.click(f'#pinned-projects-list [data-project-id="{item["project"]["id"]}"] .pinned-project-select',
                             touch=True)

        await self.open(390, 844, mobile=True, thread=worker)
        await self.wait(f"q('#worker-pane').checkVisibility() && localStorage.getItem('terrace_last_tid_{pid}') === '{worker}'")
        await choose(other)
        await self.wait(f"location.hash === '#thread/{other['coordinator']['id']}' && !q('#app').dataset.projectLoad")
        await self.dirty_summary(pid)
        await self.cdp.eval_js(f"""(() => {{
            const fetchNow = window.fetch;
            window.fetch = async (url, options) => {{
                if (url === '/api/projects/{pid}?summary=1') {{
                    await new Promise(resolve => window.releaseSummary = resolve);
                }}
                return fetchNow(url, options);
            }};
        }})()""")
        await choose(project)
        await self.wait("window.releaseSummary && q('#app').dataset.projectLoad === 'refreshing'")
        coordinator_view = (f"location.hash === '#thread/{coord}' && q('#coordinator-slot [data-thread-id=\"{coord}\"]')?.classList.contains('active') && "
                            "q('#coordinator-pane').checkVisibility() && !q('#worker-pane').checkVisibility()")
        try:
            await self.wait(coordinator_view)
        finally:
            await self.cdp.eval_js("window.releaseSummary()")
        await self.wait(f"!q('#app').dataset.projectLoad && {coordinator_view}")

    async def test_project_deletion_clears_thread_view_preferences(self):
        projects = [self.new_project(name) for name in ("Design", "Review")]
        current, other = (p["project"]["id"] for p in projects)
        await self.open(thread=projects[0]["coordinator"]["id"])

        def keys(pid):
            return [f"terrace_last_tid_{pid}", f"terrace_last_worker_tid_{pid}",
                    f"terrace_last_worker_tid_{pid}:secondary"]

        for project in projects:
            selected, worker, closed = keys(project["project"]["id"])
            await self.cdp.eval_js(f"""
                localStorage.setItem('{selected}', '{project["coordinator"]["id"]}');
                localStorage.setItem('{worker}', 'thr_saved_worker');
                localStorage.setItem('{closed}', '');
            """)

        # A deletion from another client reaches the open page through its WebSocket.
        self.api(f"/api/projects/{other}", "DELETE")
        await self.wait(f"{json.dumps(keys(other))}.every(key => localStorage.getItem(key) === null)")
        self.assertEqual(await self.cdp.eval_js(f"{json.dumps(keys(current))}.map(key => localStorage.getItem(key))"),
                         [projects[0]["coordinator"]["id"], "thr_saved_worker", ""])

        # Delete the current project through Settings as well.
        await self.open_project_page_popup(current)
        await self.click("#pp-tab-btn-settings")
        await self.cdp.eval_js("window.confirm = () => true")
        await self.click("#btn-pp-delete-project")
        await self.wait(f"q('#empty-state').checkVisibility() && {json.dumps(keys(current))}.every(key => localStorage.getItem(key) === null)")

    async def test_mobile_closed_and_open_worker_across_projects(self):
        await self.check_closed_and_open_worker_across_projects(390, 844, mobile=True)

    async def check_closed_and_open_worker_across_projects(self, width, height, *, mobile):
        project = self.new_project("Design")
        other = self.new_project("Review")
        pid, coord = project["project"]["id"], project["coordinator"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Selected worker", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Another worker", "workspace_mode": "shared", "auto_start": False,
        })

        async def switch(destination):
            if mobile:
                await self.open_phone_sidebar()
            await self.click("#btn-project-switcher", touch=mobile)
            dest = destination["project"]
            await self.click(
                f'.project-switcher-row[data-project-id="{dest["id"]}"] .project-switcher-option', touch=mobile,
            )
            await self.wait(f"q('#project-switcher-name').textContent === '{dest['name']}' && !q('#app').dataset.projectLoad")

        async def reload_project():
            await self.cdp.reload()
            await self.wait("(JSON.parse(localStorage.getItem('terrace_boot_snapshot_v1') || '{}').savedAt || 0) "
                            ">= Math.floor(performance.timeOrigin)")

        async def check_closed():
            await self.wait(f"q('#conn-dot.ok') && location.hash === '#thread/{coord}'")
            self.assertTrue(await self.cdp.eval_js("document.querySelector('#coordinator-pane').checkVisibility()"))
            self.assertFalse(await self.cdp.eval_js("document.querySelector('#worker-pane').checkVisibility()"))

        async def check_open():
            await self.wait("q('#conn-dot.ok') && q('#worker-pane').checkVisibility()")
            await self.wait("val('#worker-pane .composer-input') === 'Design draft'")
            self.assertEqual(await self.cdp.eval_js("history.state.terraceWorkerId"), worker)

        await self.open(width, height, mobile=mobile, thread=worker)
        await self.fill("#worker-pane .composer-input", "Design draft")
        close_button = "#btn-return-coordinator" if mobile else "#btn-close-worker-pane"
        await self.click(close_button, touch=mobile)
        await check_closed()
        await switch(other)
        await switch(project)
        await check_closed()
        await reload_project()
        await check_closed()

        if mobile:
            await self.open_phone_sidebar()
        await self.click(f'#worker-list [data-thread-id="{worker}"]', touch=mobile)
        await check_open()
        await switch(other)
        await switch(project)
        await check_open()
        await reload_project()
        await check_open()

        # Back restores the open entry; a reload in the other project makes the return cold.
        await self.click(close_button, touch=mobile)
        await check_closed()
        await self.cdp.eval_js("history.back()")
        await check_open()
        await switch(other)
        await reload_project()
        await self.wait("q('#conn-dot.ok') && q('#project-switcher-name').textContent === 'Review'")
        await switch(project)
        await check_open()

        # Restore an older closed entry directly from the other project.
        await self.click(close_button, touch=mobile)
        await check_closed()
        if mobile:
            await self.open_phone_sidebar()
        await self.click(f'#worker-list [data-thread-id="{worker}"]', touch=mobile)
        await check_open()
        await switch(other)
        await self.cdp.eval_js("history.go(-2)")
        await self.wait("q('#project-switcher-name').textContent === 'Design' && !q('#app').dataset.projectLoad")
        await check_closed()
        await switch(other)
        await switch(project)
        await check_closed()

    async def test_desktop_history_ignores_a_delayed_project_response(self):
        first = self.new_project("First navigation")
        second = self.new_project("Second navigation")
        cid, other_cid = first["coordinator"]["id"], second["coordinator"]["id"]
        pid, other_pid = first["project"]["id"], second["project"]["id"]

        await self.open(thread=cid)
        for target, thread in [(other_pid, other_cid), (pid, cid)]:
            await self.click("#btn-project-switcher")
            await self.click(f'.project-switcher-row[data-project-id="{target}"] .project-switcher-option')
            await self.wait(f"location.hash === '#thread/{thread}'")

        await self.dirty_summary(other_pid)
        await self.cdp.eval_js(f"""(() => {{
            const fetchNow = window.fetch.bind(window);
            window.fetch = async (url, options) => {{
                if (String(url).split('?')[0] !== '/api/projects/{other_pid}') return fetchNow(url, options);
                const response = await fetchNow(url, options);
                await new Promise(resolve => {{ window.releaseOldProject = resolve; }});
                return response;
            }};
        }})()""")
        await self.cdp.eval_js("history.back()")
        await self.wait(f"window.releaseOldProject && location.hash === '#thread/{other_cid}'")
        await self.cdp.eval_js("history.forward()")
        await self.wait(f"location.hash === '#thread/{cid}'")
        await self.wait("q('#project-switcher-name').textContent === 'First navigation'")
        await self.cdp.eval_js("""new Promise(resolve => {
            window.releaseOldProject();
            // Give the delayed HTTP body and the navigation handlers time to settle.
            setTimeout(resolve, 300);
        })""")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#project-switcher-name').textContent"),
                         "First navigation")
        self.assertEqual(await self.cdp.eval_js("location.hash"), f"#thread/{cid}")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#worker-pane').checkVisibility()"))

    async def test_worker_conversations_stay_single_pane_on_tablet_and_phone(self):
        project = self.new_project("Single conversations")
        coord, pid = project["coordinator"]["id"], project["project"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Worker only", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        for width, height in [(820, 1180), (390, 844)]:
            with self.subTest(width=width):
                await self.open(width, height, mobile=True, thread=coord)
                if width == 390:
                    await self.open_phone_sidebar()
                await self.click(f'#worker-list [data-thread-id="{worker}"]', touch=True)
                await self.wait("q('#active-thread-title').textContent === 'Worker only' && q('#btn-return-coordinator').checkVisibility()")
                await self.wait("!q('#coordinator-pane').checkVisibility() && !q('#conversation-splitter').checkVisibility()")
                await self.assert_swipe_layout(width, height)
                x, y = width - 270, 345
                await self.wait(f"q('#messages-container').contains(document.elementFromPoint({x}, {y}))")
                await self.swipe((x, y), (width - 200, y), (width - 130, y))
                await self.wait(f"location.hash === '#thread/{coord}' && !q('#worker-pane').checkVisibility()")
                await self.assert_swipe_layout(width, height)

    async def test_desktop_swipe_navigation_inactive(self):
        project = self.new_project("Desktop drag")
        await self.open(thread=project["coordinator"]["id"])
        await self.visible("#coordinator-pane")
        self.assertFalse(await self.cdp.eval_js("Boolean(document.querySelector('#drawer'))"))
        await self.cdp.send("Input.dispatchMouseEvent", {
            "type": "mousePressed", "button": "left", "clickCount": 1, "x": 620, "y": 280,
        })
        await self.cdp.send("Input.dispatchMouseEvent", {
            "type": "mouseMoved", "button": "left", "buttons": 1, "x": 820, "y": 280,
        })
        await self.cdp.send("Input.dispatchMouseEvent", {
            "type": "mouseReleased", "button": "left", "clickCount": 1, "x": 820, "y": 280,
        })
        await self.cdp.send("Emulation.setTouchEmulationEnabled", {"enabled": True})
        await self.swipe((1195, 280), (1255, 280), (1340, 280))
        await self.wait("!q('#sidebar').classList.contains('open') && !q('#swipe-hint').checkVisibility()")
        await self.assert_swipe_layout(1440, 900)

    async def test_desktop_project_approval_mode(self):
        await self.verify_project_approval_mode(1440, 900)

    async def test_mobile_project_approval_mode(self):
        await self.verify_project_approval_mode(390, 844, mobile=True)

    async def verify_project_approval_mode(self, width, height, *, mobile=False):
        (self.root / "project-approval-mode").touch()
        project = self.new_project("Project approval fixture with a long name")
        pid, cid = project["project"]["id"], project["coordinator"]["id"]
        select, pill = "#pp-approval-mode", "#project-approval-mode-pill"
        path = f"/api/projects/{pid}"
        thread_path = f"/api/threads/{cid}"

        async def open_sidebar():
            if mobile and not await self.cdp.eval_js("document.querySelector('#sidebar').classList.contains('open')"):
                await self.click("#btn-toggle-sidebar", touch=True)
                await self.wait("Math.abs(q('#sidebar').getBoundingClientRect().left) < 0.5")

        async def close_sidebar():
            if mobile and await self.cdp.eval_js("document.querySelector('#sidebar').classList.contains('open')"):
                await self.click("#btn-close-sidebar", touch=True)
                await self.wait("!q('#sidebar').classList.contains('open')")

        async def open_settings(mode):
            if not await self.cdp.eval_js("document.querySelector('#project-page').checkVisibility()"):
                await open_sidebar()
                await self.open_project_page_popup(pid, touch=mobile)
            else:
                await close_sidebar()
            await self.click("#pp-tab-btn-settings", touch=mobile)
            await self.visible("#tab-project-settings #pp-name")
            await self.visible("#pp-repo-list .project-repo-row")
            await self.wait(f"q('{select}')?.value === '{mode}'")
            await self.visible(select)

        async def no_overflow(*selectors):
            result = await self.cdp.eval_js(f"""[
              document.documentElement,
              ...{json.dumps(selectors)}.map(s => document.querySelector(s)),
            ].map(node => node.scrollWidth - node.clientWidth)""")
            self.assertEqual(result, [0] * (len(selectors) + 1))

        async def select_mode(mode, help_text, toast_label):
            await self.cdp.eval_js(f"""(() => {{
              const select = document.querySelector('{select}');
              select.value = '{mode}';
              select.dispatchEvent(new Event('change', {{bubbles: true}}));
            }})()""")
            await self.wait(f"q('#pp-approval-mode-help').textContent.includes({json.dumps(help_text)})")
            await self.wait(f"q('#toast-container').textContent.includes({json.dumps(f'Approval mode updated to {toast_label}')})")
            await no_overflow("#pp-settings-form")
            self.assertEqual(self.api(path)["project"]["approval_mode"], mode)

        # New projects default to standard with visible Standard pill and custom-rules accordion.
        self.assertEqual(project["project"]["approval_mode"], "standard")
        await self.open(width, height, mobile=mobile, thread=cid)
        await open_settings("standard")
        self.assertFalse(await self.cdp.eval_js(f"document.querySelector('{pill}').classList.contains('hidden')"))
        self.assertEqual(await self.cdp.eval_js(f"document.querySelector('{pill}').textContent"), "Standard")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#pp-approvals').classList.contains('hidden')"))
        await self.visible("#btn-pp-approval-apply-all")
        await no_overflow("#pp-settings-form")

        # Instant-save on dropdown change persists across reload WITHOUT clicking Save Project.
        await select_mode("auto_local", "Git pushes", "Auto (local & git)")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#pp-approvals').classList.contains('hidden')"))
        if mobile:
            await self.close_project_page_popup(touch=True)
        await open_sidebar()
        await self.wait(f"q('{pill}').checkVisibility() && q('{pill}').textContent === 'Auto-local'")
        await no_overflow("#btn-project-switcher")
        await self.cdp.reload()
        await self.wait(f"q('#conn-dot.ok') && q('{pill}').textContent === 'Auto-local'")
        await open_settings("auto_local")

        # A different client can change the setting while Settings is open.
        self.api(path, "PATCH", {"approval_mode": "standard"})
        await self.wait(f"q('{select}').value === 'standard' && q('{pill}').textContent === 'Standard'")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#pp-approvals').classList.contains('hidden')"))
        self.api(path, "PATCH", {"approval_mode": "auto_all"})
        await self.wait(f"q('{select}').value === 'auto_all' && q('{pill}').classList.contains('hidden')")
        self.assertTrue(await self.cdp.eval_js("document.querySelector('#pp-approvals').classList.contains('hidden')"))
        await self.close_project_page_popup(touch=mobile)
        await open_sidebar()
        await no_overflow("#btn-project-switcher")
        await close_sidebar()
        await self.wait("!q('#project-page').checkVisibility() && q('#coordinator-pane').checkVisibility()")

        # project_policy auto-approvals remain audited in the backend but render ZERO inline approval cards in chat.
        self.api(f"{thread_path}/messages", "POST", {"content": "Check automatic approval"})
        await self.wait_for_path(self.server, lambda: (self.root / "policy-approved").exists(), self.root / "terrace.log")
        self.assertEqual(self.api(path)["project"].get("needs_input_count", 0), 0)
        [record] = self.api(thread_path)["approvals"]
        self.assertEqual(record["decision"], "approved")
        self.assertEqual(record["decision_source"], "project_policy")
        self.assertEqual(record["decision_scope"], "project_policy")
        self.assertEqual(record["decided_by"], "policy:auto_all")
        await self.wait("!q('#attention-banner').checkVisibility() && document.title === window.TerraceI18n.t('page.title')")
        (self.root / "finish-policy-turn").touch()
        await self.wait("q('#messages-container').textContent.includes('I continued in the same turn')")
        self.assertEqual(self.api(path)["project"].get("needs_input_count", 0), 0)
        self.assertEqual(await self.cdp.eval_js("document.querySelectorAll('#messages-container .approval-card').length"), 0)
        await no_overflow("#messages-container")
        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && q('#messages-container').textContent.includes('I continued in the same turn')")
        self.assertEqual(await self.cdp.eval_js("document.querySelectorAll('#messages-container .approval-card').length"), 0)

        # Apply to all projects flips every project in 1 click and persists across reload.
        second = self.new_project("Second approval fixture")
        pid2 = second["project"]["id"]
        path2 = f"/api/projects/{pid2}"
        self.assertEqual(second["project"]["approval_mode"], "standard")

        await open_settings("auto_all")
        await self.click("#btn-pp-approval-apply-all", touch=mobile)
        await self.wait("""q('#toast-container').textContent.includes('Applied "Auto (all)" to all 2 projects')""")
        self.assertEqual(self.api(path)["project"]["approval_mode"], "auto_all")
        self.assertEqual(self.api(path2)["project"]["approval_mode"], "auto_all")
        await self.wait(f"q('{pill}').classList.contains('hidden') && q('{pill}').textContent === ''")
        self.assertTrue(await self.cdp.eval_js("document.querySelector('#pp-approvals').classList.contains('hidden')"))
        await self.cdp.reload()
        await self.wait(f"q('#conn-dot.ok') && q('{pill}').classList.contains('hidden')")
        self.assertEqual(self.api(path)["project"]["approval_mode"], "auto_all")
        self.assertEqual(self.api(path2)["project"]["approval_mode"], "auto_all")

        await open_settings("auto_all")
        await select_mode("standard", "Ask for approval", "Standard")
        self.assertEqual(self.api(path2)["project"]["approval_mode"], "auto_all")
        await self.click("#btn-pp-approval-apply-all", touch=mobile)
        await self.wait("""q('#toast-container').textContent.includes('Applied "Standard" to all 2 projects')""")
        self.assertEqual(self.api(path)["project"]["approval_mode"], "standard")
        self.assertEqual(self.api(path2)["project"]["approval_mode"], "standard")
        if mobile:
            await self.close_project_page_popup(touch=True)
        await open_sidebar()
        await self.wait(f"q('{pill}').checkVisibility() && q('{pill}').textContent === 'Standard'")
        await no_overflow("#btn-project-switcher")
        await self.cdp.reload()
        await self.wait(f"q('#conn-dot.ok') && q('{pill}').textContent === 'Standard'")
        self.assertEqual(self.api(path)["project"]["approval_mode"], "standard")
        self.assertEqual(self.api(path2)["project"]["approval_mode"], "standard")
        await open_settings("standard")
        await no_overflow("#pp-settings-form")
        await self.close_project_page_popup(touch=mobile)

    async def test_desktop_approval_card(self):
        await self.verify_approval_card(1440, 900)

    async def test_mobile_approval_card(self):
        await self.verify_approval_card(390, 844, mobile=True)

    async def test_ipad_approval_card(self):
        await self.verify_approval_card(820, 1180, mobile=True)

    async def verify_approval_card(self, width, height, *, mobile=False):
        approval = "#attention-approval"
        messages = "#messages-container"
        (self.root / "approval-mode").touch()
        project = self.new_project("Approval cards")
        pid = project["project"]["id"]
        cid = project["coordinator"]["id"]
        self.assertEqual(project["project"]["approval_mode"], "standard")
        rules = self.api(f"/api/projects/{pid}/approval-rules")
        self.assertEqual(rules["rules"], [])
        self.assertNotIn("suggested_rule", rules)
        await self.open(width, height, mobile=mobile, thread=cid)

        self.api(f"/api/threads/{cid}/messages", "POST", {"content": "Request an external message"})
        await self.wait("q('#messages-container').textContent.includes('I received the blocked request.')")
        await self.cdp.wait_for(f"""fetch('/api/threads/{cid}').then(r => r.json()).then(a => !a.thread.is_running)""")
        [worker] = [t for t in self.api(f"/api/projects/{pid}/threads")["threads"] if t["role"] == "worker"]
        self.assertEqual(worker["pending_request"]["owner"], "coordinator")
        self.assertFalse(self.api(f"/api/threads/{worker['id']}")["approvals"])
        self.assertTrue(await self.cdp.eval_js(
            "document.title === window.TerraceI18n.t('page.title') && !document.querySelector('.approval-card')"))
        # A forwarded text reply must trigger a fresh check without creating a grant.
        await self.fill("#composer-input", "Approved. Check again.")
        await self.click("#btn-send", touch=mobile)
        wid, initial = worker["id"], worker["pending_request"]["id"]
        await self.cdp.wait_for(f"""fetch('/api/threads/{wid}').then(r => r.json()).then(
          a => !a.thread.is_running && a.thread.pending_request?.status === 'pending' &&
               a.thread.pending_request.id !== '{initial}' && a.approvals.length === 0)""", timeout=25)
        await self.cdp.wait_for(f"""fetch('/api/threads/{cid}').then(r => r.json()).then(
          a => !a.thread.is_running && a.messages.filter(m => m.content === 'I received the blocked request.').length === 2)""")
        self.assertFalse(await self.cdp.eval_js("!!document.querySelector('.approval-card')"))
        self.api(f"/api/threads/{cid}/messages", "POST", {"content": "Review the request"})
        await self.wait("document.title === '(1) Terrace'")
        banner = f"{approval} .approval-card"
        transcript = f"{messages} .approval-card"
        await self.visible(banner)
        await self.wait(f"q('{transcript}')?.textContent.includes('Keep the update in this thread')")
        await self.wait(f"q('{banner} [data-risk=low]')?.textContent === 'Low risk'")
        await self.wait(f"q('{banner}')?.textContent.includes('This request only')")
        for theme in ("dark", "light"):
            await self.choose_theme(theme, via_js=True)
            await self.visible(f"{banner} button[data-decision=denied]")
            await self.visible(f"{banner} button[data-decision=approved]")
        self.assertEqual(await self.cdp.eval_js(f"""(() => {{
          const root = document.documentElement;
          const selectors = ['{messages}', '{approval} .approval-card'];
          return [root, ...selectors.map(s => document.querySelector(s))]
            .map(el => el.scrollWidth - el.clientWidth);
        }})()"""), [0, 0, 0])
        await self.click(f"{banner} input[type=checkbox]", touch=mobile)
        await self.wait(f"q('{transcript} input[type=checkbox]')?.checked")
        await self.click(f"{banner} button[data-decision=approved]", touch=mobile)
        await self.wait(f"q('{transcript} .approval-result[data-decision=approved]')?.textContent.includes('Fixture User')")
        await self.wait(f"q('{messages}').textContent.includes('I resumed after the approval.')")
        await self.wait(f"q('{messages}').textContent.includes('Verification complete.')")
        completed = self.api(f"/api/threads/{wid}")
        self.assertEqual(completed["thread"]["status"], "resolved")
        self.assertIsNone(completed["thread"].get("pending_request"))
        self.assertEqual([a["decision_source"] for a in completed["approvals"]], ["project_rule"])
        self.assertFalse(await self.cdp.eval_js(
            f"[...document.querySelectorAll('{messages} .msg-wrap.role-user .msg-bubble')]"
            ".some(el => el.textContent.trim() === 'Approval approved.' || el.textContent.trim() === 'Approval denied.')"
        ), "System approval decision wake-up bubble must remain hidden in timeline")
        await self.wait("!q('#attention-banner').checkVisibility() && document.title === window.TerraceI18n.t('page.title')")
        [rule] = self.api(f"/api/projects/{pid}/approval-rules")["rules"]
        self.assertEqual(rule["category"], "external_message")
        self.assertEqual(rule["target_pattern"], "release-updates-" + "long-recipient-" * 6 + "team@example.invalid")

        if width <= 760:
            await self.open_phone_sidebar()
            await self.wait("q('#sidebar').classList.contains('open') && Math.abs(q('#sidebar').getBoundingClientRect().left) < 0.5")
        await self.open_project_page_popup(pid, touch=mobile)
        await self.click("#pp-tab-btn-settings", touch=mobile)
        await self.visible("#pp-approvals")
        await self.wait("q('#pp-repo-list').children.length > 0")
        await self.click("#pp-approvals summary", touch=mobile)
        await self.wait("q('#pp-approvals').open")
        self.assertEqual(
            await self.cdp.eval_js("Array.from(document.querySelectorAll('#pp-approval-rule-category option'), o => o.value)"),
            ["external_message"],
        )
        rule_id = rule["id"]
        await self.wait(f"q('#pp-approval-rule-list [data-revoke-rule={rule_id}]')")
        await self.click(f'#pp-approval-rule-list [data-revoke-rule="{rule_id}"]', touch=mobile)
        await self.wait("q('#pp-approval-rule-list')?.textContent.includes('Revoked') && !q('#pp-approval-rule-list [data-revoke-rule]')")
        self.assertTrue(self.api(f"/api/projects/{pid}/approval-rules")["rules"][0]["revoked_at"])

    async def test_desktop_approval_card_readability(self):
        await self.verify_approval_card_readability(1440, 900)

    async def test_mobile_approval_card_readability(self):
        await self.verify_approval_card_readability(390, 844, mobile=True)

    async def verify_approval_card_readability(self, width, height, *, mobile=False):
        (self.root / "approval-readability-mode").touch()
        project = self.new_project("Approval readability")
        pid = project["project"]["id"]
        cid = project["coordinator"]["id"]
        self.api(f"/api/projects/{pid}", "PATCH", {"approval_mode": "standard"})
        await self.open(width, height, mobile=mobile, thread=cid)

        screenshot_dir = os.environ.get("TERRACE_CAPTURE_APPROVAL_SCREENSHOTS")
        tag = "mobile" if mobile else "desktop"

        async def snap(name):
            if not screenshot_dir:
                return
            out = Path(screenshot_dir)
            out.mkdir(parents=True, exist_ok=True)
            data = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (out / f"approval-card-{tag}-{name}.png").write_bytes(base64.b64decode(data["data"]))

        async def check_no_overflow(*selectors):
            diffs = await self.cdp.eval_js(f"""[
              document.documentElement,
              ...{json.dumps(selectors)}.map(s => document.querySelector(s)),
            ].map(el => el.scrollWidth - el.clientWidth)""")
            self.assertEqual(diffs, [0] * (len(selectors) + 1), f"Horizontal overflow detected: {selectors} -> {diffs}")

        self.api(f"/api/threads/{cid}/messages", "POST", {"content": "Request verbose storefront update"})
        card = "#messages-container .approval-card"
        banner_card = "#attention-approval .approval-card"
        await self.visible(banner_card)
        await self.visible(card)
        await self.wait(f"q('{card}').dataset.state === 'pending'")

        pending = await self.cdp.eval_js(f"""(() => {{
          const card = document.querySelector('{card}');
          card.scrollIntoView({{block: 'center'}});
          const action = card.querySelector('.approval-card-action');
          const risk = card.querySelector('.approval-risk[data-risk=high]');
          const scope = card.querySelector('.approval-card-header .approval-scope-pill');
          const code = card.querySelector('.approval-target-code');
          const alt = card.querySelector('.approval-alternative');
          const altText = card.querySelector('.approval-alternative-text');
          const footer = card.querySelector('.approval-card-footer');
          const csCard = getComputedStyle(card);
          const csAction = getComputedStyle(action);
          const csCode = getComputedStyle(code);
          const csAlt = getComputedStyle(altText);
          return {{
            cardHeight: card.getBoundingClientRect().height,
            actionText: action.textContent.trim(),
            actionFontSize: parseFloat(csAction.fontSize),
            riskText: risk?.textContent.trim(),
            scopeText: scope?.textContent.trim(),
            codeVisible: code.checkVisibility(),
            codeFontSize: parseFloat(csCode.fontSize),
            codeFontFamily: csCode.fontFamily,
            codeOverflowY: csCode.overflowY,
            codeClientHeight: code.clientHeight,
            codeScrollHeight: code.scrollHeight,
            codeRect: code.getBoundingClientRect().toJSON(),
            codeBgDiffers: csCode.backgroundColor !== csCard.backgroundColor,
            altVisible: altText.checkVisibility(),
            altText: altText.textContent.trim(),
            altFontSize: parseFloat(csAlt.fontSize),
            altFontFamily: csAlt.fontFamily,
            altRect: alt.getBoundingClientRect().toJSON(),
            footerRect: footer.getBoundingClientRect().toJSON(),
            hasFold: Boolean(card.querySelector('.approval-card-fold')),
          }};
        }})()""")
        self.assertEqual(pending["riskText"], "High risk")
        self.assertEqual(pending["scopeText"], "This request only")
        self.assertGreaterEqual(pending["actionFontSize"], 14.0)
        self.assertTrue(pending["codeVisible"])
        self.assertLessEqual(pending["codeFontSize"], 12.5)
        self.assertEqual(pending["codeOverflowY"], "auto")
        self.assertLessEqual(pending["codeClientHeight"], 112)
        self.assertGreater(pending["codeScrollHeight"], pending["codeClientHeight"])
        self.assertTrue(pending["codeBgDiffers"])
        self.assertTrue(pending["altVisible"])
        self.assertIn("Wait for the sample copy update", pending["altText"])
        self.assertLessEqual(pending["altFontSize"], 13.0)
        self.assertNotEqual(pending["altFontFamily"], pending["codeFontFamily"])
        self.assertGreaterEqual(pending["altRect"]["top"], pending["codeRect"]["bottom"])
        self.assertGreaterEqual(pending["footerRect"]["top"], pending["altRect"]["bottom"])
        self.assertFalse(pending["hasFold"])
        await check_no_overflow("#messages-container", card, banner_card, f"{card} .approval-target-code")
        banner_buttons_visible = await self.cdp.eval_js(f"""(() => {{
          const box = document.querySelector('{banner_card}').getBoundingClientRect();
          const approve = document.querySelector('{banner_card} button[data-decision=approved]').getBoundingClientRect();
          const deny = document.querySelector('{banner_card} button[data-decision=denied]').getBoundingClientRect();
          return approve.bottom <= box.bottom + 1 && deny.bottom <= box.bottom + 1;
        }})()""")
        self.assertTrue(banner_buttons_visible, "Pending banner Approve/Deny buttons should fit without scrolling")
        await snap("pending")

        # Approve via the banner button and verify compact decided card with collapsed details.
        await self.click(f"{banner_card} button[data-decision=approved]", touch=mobile)
        await self.wait(f"q('{card} .approval-result[data-decision=approved]')?.textContent.includes('Fixture User')")
        await self.wait("q('#messages-container').textContent.includes('Storefront collection update completed after approval.')")
        await self.wait("!q('#attention-banner').checkVisibility()")
        self.assertFalse(await self.cdp.eval_js(
            "[...document.querySelectorAll('#messages-container .msg-wrap.role-user .msg-bubble')]"
            ".some(el => el.textContent.trim() === 'Approval approved.' || el.textContent.trim() === 'Approval denied.')"
        ), "Approved wake-up user bubble must not render live")

        collapsed = await self.cdp.eval_js(f"""(() => {{
          const card = document.querySelector('{card}');
          card.scrollIntoView({{block: 'center'}});
          const fold = card.querySelector('.approval-card-fold');
          const status = card.querySelector('.approval-result[data-decision=approved]');
          const icon = card.querySelector('.approval-status-badge .approval-status-icon');
          const code = card.querySelector('.approval-target-code');
          const alt = card.querySelector('.approval-alternative-text');
          return {{
            state: card.dataset.state,
            cardHeight: card.getBoundingClientRect().height,
            statusRole: status?.getAttribute('role'),
            statusText: status?.textContent.trim(),
            hasSvgIcon: Boolean(icon && icon.tagName.toLowerCase() === 'svg'),
            hasFold: Boolean(fold),
            foldOpen: Boolean(fold?.open),
            codeVisible: Boolean(code?.checkVisibility()),
            altVisible: Boolean(alt?.checkVisibility()),
            hasButtons: Boolean(card.querySelector('button[data-decision]')),
          }};
        }})()""")
        self.assertEqual(collapsed["state"], "approved")
        self.assertEqual(collapsed["statusRole"], "status")
        self.assertIn("Approved", collapsed["statusText"])
        self.assertIn("Fixture User", collapsed["statusText"])
        self.assertTrue(collapsed["hasSvgIcon"])
        self.assertTrue(collapsed["hasFold"])
        self.assertFalse(collapsed["foldOpen"])
        self.assertFalse(collapsed["codeVisible"])
        self.assertFalse(collapsed["altVisible"])
        self.assertFalse(collapsed["hasButtons"])
        self.assertLess(collapsed["cardHeight"], pending["cardHeight"])
        await check_no_overflow("#messages-container", card)
        await snap("decided-collapsed")

        # Expand the decided card details and verify Target, Scope, and Alternative are cleanly shown.
        await self.click(f"{card} .approval-card-fold-trigger", touch=mobile)
        await self.wait(f"q('{card} .approval-card-fold')?.open === true")
        expanded = await self.cdp.eval_js(f"""(() => {{
          const card = document.querySelector('{card}');
          const code = card.querySelector('.approval-target-code');
          const scope = card.querySelector('.approval-meta-row .approval-scope-pill');
          const alt = card.querySelector('.approval-alternative-text');
          return {{
            codeVisible: Boolean(code?.checkVisibility()),
            codeClientHeight: code?.clientHeight,
            codeScrollHeight: code?.scrollHeight,
            scopeVisible: Boolean(scope?.checkVisibility()),
            scopeText: scope?.textContent.trim(),
            altVisible: Boolean(alt?.checkVisibility()),
          }};
        }})()""")
        self.assertTrue(expanded["codeVisible"])
        self.assertLessEqual(expanded["codeClientHeight"], 112)
        self.assertGreater(expanded["codeScrollHeight"], expanded["codeClientHeight"])
        self.assertTrue(expanded["scopeVisible"])
        self.assertEqual(expanded["scopeText"], "This request only")
        self.assertTrue(expanded["altVisible"])
        await check_no_overflow("#messages-container", card, f"{card} .approval-target-code")
        await snap("decided-expanded")

        # Also exercise denied decided state cleanly on the same thread so visual check sees both states.
        self.api(f"/api/threads/{cid}/messages", "POST", {"content": "Request denied storefront update"})
        await self.visible(banner_card)
        await self.click(f"{banner_card} button[data-decision=denied]", touch=mobile)
        await self.wait("q('#messages-container .approval-card[data-state=denied] .approval-result[data-decision=denied]')")
        await self.wait("q('#messages-container').textContent.includes('Cache purge skipped after denial.')")
        denied = await self.cdp.eval_js("""(() => {
          const card = document.querySelector('#messages-container .approval-card[data-state=denied]');
          card.scrollIntoView({block: 'center'});
          const fold = card.querySelector('.approval-card-fold');
          const status = card.querySelector('.approval-result[data-decision=denied]');
          return {
            statusText: status?.textContent.trim(),
            hasTime: Boolean(status?.querySelector('time')),
            foldOpen: Boolean(fold?.open),
            hasSvgIcon: Boolean(card.querySelector('.approval-status-badge .approval-status-icon')),
          };
        })()""")
        self.assertIn("Denied", denied["statusText"])
        self.assertIn("Fixture User", denied["statusText"])
        self.assertTrue(denied["hasTime"])
        self.assertFalse(denied["foldOpen"])
        self.assertTrue(denied["hasSvgIcon"])
        self.assertFalse(await self.cdp.eval_js(
            "[...document.querySelectorAll('#messages-container .msg-wrap.role-user .msg-bubble')]"
            ".some(el => el.textContent.trim() === 'Approval approved.' || el.textContent.trim() === 'Approval denied.')"
        ), "Approval wake-up user bubbles must not render live after approve or deny")
        await check_no_overflow("#messages-container", "#messages-container .approval-card[data-state=denied]")
        await snap("denied-collapsed")
        if screenshot_dir and not mobile:
            await self.cdp.eval_js("document.documentElement.dataset.theme = 'dark'")
            await snap("dark-decided")

        # Verify backend kept both audit wake-up messages with hidden_context AND reload still hides them.
        thread_messages = self.api(f"/api/threads/{cid}")["messages"]
        hidden_wakeups = [
            m for m in thread_messages
            if m["role"] == "user" and m["content"] in ("Approval approved.", "Approval denied.")
            and str(m.get("hidden_context") or "").startswith("Approval ")
        ]
        self.assertEqual([m["content"] for m in hidden_wakeups], ["Approval approved.", "Approval denied."])
        await self.cdp.reload()
        await self.wait(
            "q('#conn-dot.ok')"
            " && q('#messages-container .approval-card[data-state=approved] .approval-result[data-decision=approved]')"
            " && q('#messages-container .approval-card[data-state=denied] .approval-result[data-decision=denied]')"
            " && q('#messages-container').textContent.includes('Cache purge skipped after denial.')"
        )
        self.assertFalse(await self.cdp.eval_js(
            "[...document.querySelectorAll('#messages-container .msg-wrap.role-user .msg-bubble')]"
            ".some(el => el.textContent.trim() === 'Approval approved.' || el.textContent.trim() === 'Approval denied.')"
        ), "Approval wake-up user bubbles must remain hidden after page reload")

    @go_chrome_harness.with_sso
    async def test_desktop_approval_structured_preview(self):
        await self.verify_approval_structured_preview(1440, 900)

    @go_chrome_harness.with_sso
    async def test_mobile_approval_structured_preview(self):
        await self.verify_approval_structured_preview(390, 844, mobile=True)

    async def verify_approval_structured_preview(self, width, height, *, mobile=False):
        (self.root / "approval-preview-mode").touch()
        project = self.new_project("Approval preview")
        pid = project["project"]["id"]
        cid = project["coordinator"]["id"]
        self.api(f"/api/projects/{pid}", "PATCH", {"approval_mode": "standard"})
        await self.open(width, height, mobile=mobile, thread=cid)

        screenshot_dir = os.environ.get("TERRACE_CAPTURE_APPROVAL_PREVIEW_SCREENSHOTS")
        tag = "mobile" if mobile else "desktop"

        async def snap(name):
            if not screenshot_dir:
                return
            out = Path(screenshot_dir)
            out.mkdir(parents=True, exist_ok=True)
            data = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (out / f"approval-preview-{tag}-{name}.png").write_bytes(base64.b64decode(data["data"]))

        async def check_no_overflow(*selectors):
            diffs = await self.cdp.eval_js(f"""[
              document.documentElement,
              ...{json.dumps(selectors)}.map(s => document.querySelector(s)),
            ].map(el => el.scrollWidth - el.clientWidth)""")
            self.assertEqual(diffs, [0] * (len(selectors) + 1), f"Horizontal overflow detected: {selectors} -> {diffs}")

        # 1. Pending card with title, fields, body, unified diff, and XSS payloads.
        self.api(f"/api/threads/{cid}/messages", "POST", {"content": "Request previewed release email"})
        card = "#messages-container .approval-card"
        banner_card = "#attention-approval .approval-card"
        await self.visible(banner_card)
        await self.visible(card)
        await self.wait(
            f"q('{card} .approval-preview')?.checkVisibility()"
            " && q('#messages-container').textContent.includes('Approval requested with structured preview.')"
        )

        pending = await self.cdp.eval_js(f"""(() => {{
          const card = document.querySelector('{card}');
          card.scrollIntoView({{block: 'center'}});
          const preview = card.querySelector('.approval-preview');
          const title = preview.querySelector('.approval-preview-title');
          const toggle = preview.querySelector('.approval-preview-toggle');
          const labels = [...preview.querySelectorAll('.approval-preview-label')].map(el => el.textContent);
          const values = [...preview.querySelectorAll('.approval-preview-value')].map(el => el.textContent);
          const body = preview.querySelector('.approval-preview-body');
          const diff = preview.querySelector('.approval-preview-diff');
          const footer = card.querySelector('.approval-card-footer');
          return {{
            xssTriggered: typeof window.__xss !== 'undefined',
            injectedNodes: preview.querySelectorAll('script, img, iframe, svg').length,
            titleText: title?.textContent,
            toggleText: toggle?.textContent,
            toggleExpanded: toggle?.getAttribute('aria-expanded'),
            labels,
            values,
            bodyText: body?.textContent,
            bodyClientHeight: body?.clientHeight,
            bodyScrollHeight: body?.scrollHeight,
            diffText: diff?.textContent,
            diffClientHeight: diff?.clientHeight,
            diffScrollHeight: diff?.scrollHeight,
            diffAddCount: preview.querySelectorAll('.approval-diff-add').length,
            diffDelCount: preview.querySelectorAll('.approval-diff-del').length,
            diffHunkCount: preview.querySelectorAll('.approval-diff-hunk').length,
            diffMetaCount: preview.querySelectorAll('.approval-diff-meta').length,
            diffCtxCount: preview.querySelectorAll('.approval-diff-ctx').length,
            previewAboveFooter: preview.getBoundingClientRect().bottom <= footer.getBoundingClientRect().top + 1,
          }};
        }})()""")
        self.assertFalse(pending["xssTriggered"], "XSS payload executed inside approval preview")
        self.assertEqual(pending["injectedNodes"], 0, "Untrusted HTML tags must not be parsed as DOM nodes")
        self.assertEqual(pending["titleText"], "Release email & config patch <img src=x onerror=window.__xss=1>")
        self.assertEqual(pending["toggleText"], "Expand")
        self.assertEqual(pending["toggleExpanded"], "false")
        self.assertEqual(pending["labels"], ["Recipient", "Subject", "Channel", "Environment"])
        self.assertEqual(pending["values"][1], "v2.4.0 rollout <script>window.__xss=2</script>")
        self.assertIn('<img src=x onerror="window.__xss=3">', pending["bodyText"])
        self.assertIn("<script>window.__xss=4</script>", pending["bodyText"])
        self.assertLessEqual(pending["bodyClientHeight"], 220)
        self.assertIn("+  literal: <script>window.__xss=5</script>", pending["diffText"])
        self.assertLessEqual(pending["diffClientHeight"], 220)
        self.assertEqual(pending["diffAddCount"], 3)
        self.assertEqual(pending["diffDelCount"], 2)
        self.assertEqual(pending["diffHunkCount"], 1)
        self.assertEqual(pending["diffMetaCount"], 3)
        self.assertEqual(pending["diffCtxCount"], 3)
        self.assertTrue(pending["previewAboveFooter"])
        banner_buttons_visible = await self.cdp.eval_js(f"""(() => {{
          const box = document.querySelector('{banner_card}').getBoundingClientRect();
          const approve = document.querySelector('{banner_card} button[data-decision=approved]').getBoundingClientRect();
          const deny = document.querySelector('{banner_card} button[data-decision=denied]').getBoundingClientRect();
          const fold = document.querySelector('{banner_card} .approval-preview-banner-fold');
          return {{
            buttonsFit: approve.bottom <= box.bottom + 1 && deny.bottom <= box.bottom + 1,
            bannerFoldCollapsed: Boolean(fold && !fold.open),
          }};
        }})()""")
        self.assertTrue(banner_buttons_visible["buttonsFit"], "Banner Approve/Deny buttons should fit without scrolling")
        self.assertTrue(banner_buttons_visible["bannerFoldCollapsed"], "Banner preview should stay compact until expanded")
        await check_no_overflow("#messages-container", card, banner_card, f"{card} .approval-preview")
        await snap("pending-light")

        # Expand / collapse long preview body & diff without yanking scroll position away.
        await self.click(f"{card} .approval-preview-toggle", touch=mobile)
        await self.wait(f"q('{card} .approval-preview')?.dataset.expanded === 'true'")
        expanded_state = await self.cdp.eval_js(f"""(async () => {{
          await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
          const box = document.querySelector('#messages-container');
          const preview = document.querySelector('{card} .approval-preview');
          const toggle = preview.querySelector('.approval-preview-toggle');
          const body = preview.querySelector('.approval-preview-body');
          const boxRect = box.getBoundingClientRect();
          const toggleRect = toggle.getBoundingClientRect();
          const hit = document.elementFromPoint(toggleRect.x + toggleRect.width / 2, toggleRect.y + toggleRect.height / 2);
          return {{
            toggleText: toggle.textContent,
            ariaExpanded: toggle.getAttribute('aria-expanded'),
            bodyHeight: body.clientHeight,
            toggleInView: toggleRect.top >= boxRect.top - 1 && toggleRect.bottom <= boxRect.bottom + 1,
            toggleHittable: Boolean(hit && toggle.contains(hit)),
          }};
        }})()""")
        self.assertEqual(expanded_state["toggleText"], "Collapse")
        self.assertEqual(expanded_state["ariaExpanded"], "true")
        self.assertGreaterEqual(expanded_state["bodyHeight"], pending["bodyClientHeight"])
        self.assertTrue(expanded_state["toggleInView"], "Expanding approval preview must keep toggle in view")
        self.assertTrue(expanded_state["toggleHittable"], "Expanded approval preview toggle must remain clickable")
        await self.click(f"{card} .approval-preview-toggle", touch=mobile)
        await self.wait(f"q('{card} .approval-preview')?.dataset.expanded === 'false'")

        # Dark theme + Chinese locale parity without horizontal overflow.
        await self.choose_theme("dark", via_js=True)
        await check_no_overflow("#messages-container", card, banner_card, f"{card} .approval-preview")
        await snap("pending-dark")
        await self.cdp.eval_js("document.getElementById('btn-lang').click()")
        await self.wait(f"q('{card} .approval-preview-toggle')?.textContent === '展开'")
        await self.wait(f"q('{banner_card} .approval-fold-preview-pill')?.textContent === '预览'")
        await self.cdp.eval_js("document.getElementById('btn-lang').click()")
        await self.wait(f"q('{card} .approval-preview-toggle')?.textContent === 'Expand'")
        await self.choose_theme("light", via_js=True)

        # 2. Approve via SSO banner button -> decided card collapses preview automatically.
        await self.click(f"{banner_card} button[data-decision=approved]", touch=mobile)
        await self.wait(f"q('{card} .approval-result[data-decision=approved]')?.textContent.includes('Fixture User')")
        await self.wait("q('#messages-container').textContent.includes('Approved action completed cleanly.')")
        await self.wait("!q('#attention-banner').checkVisibility()")

        decided_collapsed = await self.cdp.eval_js(f"""(() => {{
          const card = document.querySelector('{card}[data-state=approved]');
          card.scrollIntoView({{block: 'center'}});
          const fold = card.querySelector('.approval-card-fold');
          const preview = card.querySelector('.approval-preview');
          const pill = card.querySelector('.approval-fold-preview-pill');
          return {{
            foldOpen: Boolean(fold?.open),
            previewVisible: Boolean(preview?.checkVisibility()),
            pillText: pill?.textContent,
          }};
        }})()""")
        self.assertFalse(decided_collapsed["foldOpen"])
        self.assertFalse(decided_collapsed["previewVisible"])
        self.assertEqual(decided_collapsed["pillText"], "Preview")
        await check_no_overflow("#messages-container", f"{card}[data-state=approved]")
        await snap("decided-collapsed-light")

        # Expanding Details reveals the full structured preview cleanly.
        await self.click(f"{card}[data-state=approved] .approval-card-fold-trigger", touch=mobile)
        await self.wait(f"q('{card}[data-state=approved] .approval-card-fold')?.open === true")
        self.assertTrue(await self.cdp.eval_js(
            f"Boolean(document.querySelector('{card}[data-state=approved] .approval-preview')?.checkVisibility())"
        ))
        await check_no_overflow("#messages-container", f"{card}[data-state=approved]", f"{card}[data-state=approved] .approval-preview")
        await snap("decided-expanded-light")
        await self.choose_theme("dark", via_js=True)
        await snap("decided-expanded-dark")
        await self.choose_theme("light", via_js=True)

        # 3. Denied structured preview card collapses preview automatically and remains expandable.
        self.api(f"/api/threads/{cid}/messages", "POST", {"content": "Request denied previewed patch"})
        await self.visible(banner_card)
        await self.click(f"{banner_card} button[data-decision=denied]", touch=mobile)
        await self.wait("q('#messages-container .approval-card[data-state=denied] .approval-result[data-decision=denied]')")
        await self.wait("q('#messages-container').textContent.includes('Rate-limit override skipped after denial.')")
        denied_state = await self.cdp.eval_js("""(() => {
          const card = document.querySelector('#messages-container .approval-card[data-state=denied]');
          return {
            foldOpen: Boolean(card.querySelector('.approval-card-fold')?.open),
            previewVisible: Boolean(card.querySelector('.approval-preview')?.checkVisibility()),
            hasPill: Boolean(card.querySelector('.approval-fold-preview-pill')),
          };
        })()""")
        self.assertFalse(denied_state["foldOpen"])
        self.assertFalse(denied_state["previewVisible"])
        self.assertTrue(denied_state["hasPill"])

        # 4. Legacy approval without preview keeps 100% no-preview parity.
        self.api(f"/api/threads/{cid}/messages", "POST", {"content": "Request legacy no-preview approval"})
        await self.visible(banner_card)
        legacy_pending = await self.cdp.eval_js("""(() => {
          const cards = [...document.querySelectorAll('#messages-container .approval-card[data-state=pending]')];
          const card = cards[cards.length - 1];
          const banner = document.querySelector('#attention-approval .approval-card');
          return {
            cardHasPreview: Boolean(card?.querySelector('.approval-preview')),
            bannerHasPreview: Boolean(banner?.querySelector('.approval-preview')),
          };
        })()""")
        self.assertFalse(legacy_pending["cardHasPreview"])
        self.assertFalse(legacy_pending["bannerHasPreview"])
        await self.click(f"{banner_card} button[data-decision=approved]", touch=mobile)
        await self.wait("!q('#attention-banner').checkVisibility()")
        await self.wait("document.querySelectorAll('#messages-container .approval-card[data-state=approved]').length === 2")
        legacy_decided = await self.cdp.eval_js("""(() => {
          const cards = [...document.querySelectorAll('#messages-container .approval-card[data-state=approved]')];
          const card = cards[cards.length - 1];
          return {
            hasPreview: Boolean(card.querySelector('.approval-preview')),
            hasPill: Boolean(card.querySelector('.approval-fold-preview-pill')),
          };
        })()""")
        self.assertFalse(legacy_decided["hasPreview"])
        self.assertFalse(legacy_decided["hasPill"])

        # 5. Reload persists structured previews from SQLite migration 41, collapsed by default.
        await self.cdp.reload()
        await self.wait(
            "q('#conn-dot.ok')"
            " && document.querySelectorAll('#messages-container .approval-card[data-state=approved]').length === 2"
            " && q('#messages-container .approval-card[data-state=denied]')"
        )
        reloaded = await self.cdp.eval_js("""(() => {
          const first = document.querySelector('#messages-container .approval-card[data-state=approved]');
          return {
            xssTriggered: typeof window.__xss !== 'undefined',
            foldOpen: Boolean(first.querySelector('.approval-card-fold')?.open),
            hasPreview: Boolean(first.querySelector('.approval-preview')),
            titleText: first.querySelector('.approval-preview-title')?.textContent,
          };
        })()""")
        self.assertFalse(reloaded["xssTriggered"])
        self.assertFalse(reloaded["foldOpen"])
        self.assertTrue(reloaded["hasPreview"])
        self.assertEqual(reloaded["titleText"], "Release email & config patch <img src=x onerror=window.__xss=1>")

    async def test_desktop_worker_progress(self):
        await self.verify_worker_progress(1440, 900)

    async def test_ipad_worker_progress(self):
        await self.verify_worker_progress(820, 1180, mobile=True)

    async def test_mobile_worker_progress(self):
        await self.verify_worker_progress(390, 844, mobile=True)

    async def test_desktop_tall_worker_plan_preserves_scroll_and_unread(self):
        await self.verify_tall_worker_plan(1440, 900)

    async def test_mobile_tall_worker_plan_preserves_scroll_and_unread(self):
        await self.verify_tall_worker_plan(390, 844, mobile=True)

    async def verify_tall_worker_plan(self, width, height, *, mobile=False):
        prefix = "worker-" if width >= 1024 else ""
        pane = f"#{prefix}messages-container"
        (self.root / "progress-mode").touch()
        pid = self.new_project("Tall plan")["project"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Tall plan worker", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        path = f"/api/threads/{worker}"
        await self.open(width, height, mobile=mobile, thread=worker)
        await self.fill(f"#{prefix}composer-input", "Publish a tall plan")
        await self.click(f"#{prefix}btn-send", touch=mobile)
        await self.wait("q('.msg-wrap.is-streaming .msg-bubble')?.textContent.includes('Publish a tall plan is streaming.')")
        (self.root / "publish-plan").touch()
        await self.wait("q('#worker-plan[open] li:last-child .worker-plan-note')?.textContent.includes('Verify result 14')")

        position = """(() => {
            const pane = document.querySelector('#worker-plan').parentElement;
            const step = document.querySelector('#worker-plan-steps li:nth-child(7)');
            return step.getBoundingClientRect().top - pane.getBoundingClientRect().top;
        })()"""
        await self.wheel_chat(await self.cdp.eval_js(position) + 4, pane)
        await self.visible(f"#{prefix}btn-scroll-bottom")
        self.assertGreater(await self.cdp.eval_js(f"""(() => {{
            const box = document.querySelector({json.dumps(pane)});
            return box.scrollHeight - box.clientHeight - box.scrollTop;
        }})()"""), 160)
        old_position = await self.cdp.eval_js(position)
        self.assertAlmostEqual(old_position, -4, delta=1)
        (self.root / "grow-plan").touch()
        await self.wait("q('.worker-plan-note')?.textContent.includes('More detail 14.')")
        self.assertAlmostEqual(await self.cdp.eval_js(position), old_position, delta=1)

        await self.click(f"#{prefix}btn-scroll-bottom", touch=mobile)
        await self.wait("""(() => {
            const pane = q('#worker-plan').parentElement;
            return pane.scrollHeight - pane.clientHeight - pane.scrollTop <= 1;
        })()""")
        async with self.websocket() as ws:
            (self.root / "complete-plan").touch()
            done = await self.event(ws, "message.done", lambda d: d["thread_id"] == worker)
            last = done["message"]["id"]
            row = f'[data-msg-id="{last}"]'
            await self.wait(f"q({json.dumps(row)} + ' .msg-bubble')?.textContent === 'The tall plan is ready.' && "
                            f"q('#{prefix}btn-stop').classList.contains('hidden')")
            await self.wait(f"q({json.dumps(row)}).getBoundingClientRect().bottom <= "
                            f"q('{pane}').getBoundingClientRect().top")
            thread = self.api(path)["thread"]
            self.assertNotEqual(thread["last_read_message_id"], last)
            self.assertEqual(thread["unread_count"], 1)
            delta = await self.cdp.eval_js(
                f"document.querySelector({json.dumps(row)}).getBoundingClientRect().bottom - "
                f"document.querySelector('{pane}').getBoundingClientRect().bottom"
            )
            await self.wheel_chat(delta, pane)
            await self.event(ws, "thread.read", lambda d: d["last_read_message_id"] == last)
        self.assertEqual(self.api(path)["thread"]["unread_count"], 0)

    async def verify_worker_progress(self, width, height, *, mobile=False):
        prefix = "worker-" if width >= 1024 else ""
        input_box = f"#{prefix}composer-input"
        send = f"#{prefix}btn-send"
        (self.root / "progress-mode").touch()
        project = self.new_project("Progress")
        pid = project["project"]["id"]
        coord = project["coordinator"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Build progress fixture", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        thread_path = f"/api/threads/{worker}"
        item = f'.thread-item[data-thread-id="{worker}"]'
        chip = item + " .worker-progress-chip"
        bottom = """(() => {
            const pane = q('#worker-plan').parentElement;
            return pane.scrollHeight - pane.clientHeight - pane.scrollTop <= 2;
        })()"""

        async def assert_inline_plan():
            self.assertEqual(await self.cdp.eval_js("""(() => {
                const plan = document.querySelector('#worker-plan');
                const pane = plan.parentElement;
                const messages = pane.querySelector('.message-list');
                const last = Array.from(pane.querySelectorAll('[data-msg-id]')).at(-1);
                const planRect = plan.getBoundingClientRect(), lastRect = last.getBoundingClientRect();
                const trigger = plan.querySelector('summary');
                return {
                    inHeader: !!document.querySelector('.chat-header #worker-plan'),
                    lastChild: pane.lastElementChild === plan && plan.previousElementSibling === messages,
                    messagesSeparated: messages.contains(last) && !messages.contains(plan),
                    sameNode: !window.fixturePlan || window.fixturePlan === plan,
                    hasMessageId: !!plan.querySelector('[data-msg-id]') || plan.hasAttribute('data-msg-id'),
                    below: planRect.top >= lastRect.bottom - 1,
                    aligned: Math.abs(planRect.left - lastRect.left) <= 1 &&
                        Math.abs(planRect.right - lastRect.right) <= 1 && planRect.width <= 760,
                    overflow: Math.max(...[pane, plan, trigger].map(el => el.scrollWidth - el.clientWidth)),
                };
            })()"""), {
                "inHeader": False, "lastChild": True, "sameNode": True, "hasMessageId": False,
                "messagesSeparated": True, "below": True, "aligned": True, "overflow": 0,
            })
            await self.assert_swipe_layout(width, height)

        await self.cdp.send("Emulation.setEmulatedMedia", {
            "features": [{"name": "prefers-color-scheme", "value": "light"}],
        })
        await self.open(width, height, mobile=mobile, thread=worker)
        await self.wait("!q('#worker-plan').checkVisibility()")
        await self.cdp.eval_js("window.fixturePlan = document.querySelector('#worker-plan')")
        await self.fill(input_box, "Publish the plan")
        await self.click(send, touch=mobile)
        await self.wait("q('.msg-wrap.is-streaming .msg-bubble')?.textContent.includes('Publish the plan is streaming.')")
        await self.wait(bottom)
        (self.root / "publish-plan").touch()
        await self.wait("q('#worker-plan[open] #worker-plan-steps li')?.checkVisibility()")
        await self.wait("q('.worker-plan-label').textContent === 'Plan' && q('#worker-plan-count').textContent === '0/3'")
        await self.wait(bottom)
        await assert_inline_plan()
        self.assertEqual(await self.cdp.eval_js(
            "Array.from(document.querySelectorAll('#worker-plan-steps li'), row => row.dataset.status)"
        ), ["in_progress", "pending", "blocked"])
        await self.wait("q('.worker-plan-note').textContent === 'Treat <tag> as text.' && !q('.worker-plan-note tag')")
        await self.wait(f"q({json.dumps(chip)})?.textContent === '1/3'")
        if width <= 760:
            await self.open_phone_sidebar()
            await self.visible(chip)
            await self.click(item, touch=True)
            await self.wait("!q('#sidebar').classList.contains('open') && q('#sidebar').getBoundingClientRect().right <= 0.5")

        await self.click("#worker-plan-trigger", touch=mobile)
        await self.wait("!q('#worker-plan').open && q('#worker-plan-current').checkVisibility() && "
                        "q('#worker-plan-current').textContent === 'Step 1 of 3 · Read'")
        (self.root / "advance-plan").touch()
        await self.wait("!q('#worker-plan').open && q('#worker-plan-count').textContent === '1/3' && "
                        "q('#worker-plan-current').textContent.startsWith('Step 2 of 3 · Build ')")
        await self.wait(f"q({json.dumps(chip)})?.textContent === '2/3'")
        for bar in ("#worker-plan-progress", item + " .worker-progress-track > div"):
            self.assertAlmostEqual(await self.cdp.eval_js(
                f"parseFloat(document.querySelector({json.dumps(bar)}).style.width)"
            ), 100 / 3, places=3)
        await self.wait("q('.role-assistant .msg-bubble')?.textContent === 'Checklist published.' "
                        f"&& !q('.msg-wrap.is-streaming') && q('#{prefix}btn-stop').classList.contains('hidden')")
        await assert_inline_plan()

        if prefix:
            await self.click("#btn-close-worker-pane")
        else:
            await self.cdp.eval_js(f"location.hash = '#thread/{coord}'")
        await self.wait(f"location.hash === '#thread/{coord}' && !q('#worker-plan').checkVisibility()")
        await self.cdp.eval_js(f"location.hash = '#thread/{worker}'")
        await self.wait("q('#worker-plan').checkVisibility() && !q('#worker-plan').open")
        await self.fill(input_box, "Continue with the plan")
        await self.click(send, touch=mobile)
        await self.wait("q('.msg-wrap.is-streaming .msg-bubble')?.textContent.includes('Continue with the plan is streaming.') "
                        "&& !q('#worker-plan').open")
        await self.wait(bottom)
        await assert_inline_plan()

        if mobile:
            await self.click("#worker-plan-trigger", touch=True)
        else:
            await self.focus("#worker-plan-trigger")
            await self.cdp.send("Input.dispatchKeyEvent", {
                "type": "keyDown", "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13, "text": "\r",
            })
            await self.cdp.send("Input.dispatchKeyEvent", {
                "type": "keyUp", "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13,
            })
        await self.wait("q('#worker-plan[open] [aria-current=step] .worker-plan-step-title')?.textContent.startsWith('Build ')")
        await self.wait(bottom)

        for theme in ("light", "dark"):
            with self.subTest(theme=theme, viewport=(width, height)):
                if theme == "dark":
                    await self.choose_theme("dark", via_js=True)
                await self.wait(f"document.documentElement.dataset.theme === '{theme}'")
                await assert_inline_plan()
                if mobile:
                    top, keyboard_height = (260, 620) if width == 820 else (0, 480)
                    await self.cdp.eval_js(f"""(() => {{
                        Object.defineProperty(visualViewport, 'offsetTop', {{configurable: true, value: {top}}});
                        Object.defineProperty(visualViewport, 'height', {{configurable: true, value: {keyboard_height}}});
                        visualViewport.dispatchEvent(new Event('resize'));
                    }})()""")
                    await self.wait(f"q('#app').clientHeight === {keyboard_height}")
                    await self.wait(bottom)
                    await assert_inline_plan()
                    await self.cdp.eval_js("""
                        delete visualViewport.offsetTop;
                        delete visualViewport.height;
                        visualViewport.dispatchEvent(new Event('resize'));
                    """)
                    await self.wait(f"q('#app').clientHeight === {height}")
                    await self.wait(bottom)

        async with self.websocket() as ws:
            (self.root / "complete-plan").touch()
            await self.wait("q('#worker-plan[open] .worker-plan-step[data-status=skipped]') && "
                            "q('#worker-plan-count').textContent === '2/3'")
            done = await self.event(ws, "message.done", lambda d: d["thread_id"] == worker)
            last = done["message"]["id"]
            await self.event(ws, "thread.read", lambda d: d["last_read_message_id"] == last)
        await self.wait(bottom)
        await assert_inline_plan()

        last_row = f'[data-msg-id="{last}"]'
        prior = self.api(thread_path)["messages"][-2]["id"]
        async with self.websocket() as ws:
            await self.mark_unread_from(last_row)
            marked = await self.event(ws, "thread.read", lambda d: d["thread_id"] == worker and d["unread_count"] == 1)
            self.assertEqual(marked["last_read_message_id"], prior)
        await self.wait(f"q('.unread-divider')?.nextElementSibling === q({json.dumps(last_row)}) && "
                        "q('.unread-divider-pill > span').textContent === 'New'")
        await self.cdp.eval_js("document.querySelector('#btn-lang').click()")
        await self.wait("q('.unread-divider-pill > span')?.textContent === '新' && "
                        "q('.worker-plan-label').textContent === '步骤' && "
                        "q('#worker-plan-steps [data-status=skipped]').textContent.includes('已跳过')")
        await assert_inline_plan()

        await self.cdp.wait_for(f"fetch('{thread_path}').then(r => r.json()).then(a => a.thread.status === 'done')")
        self.api(thread_path + "/resolve", "POST")
        await self.wait(f"q({json.dumps('#resolved-list ' + item)}) && q('#worker-plan[open]')")
        await self.click("#worker-plan-trigger", touch=mobile)
        await self.wait("!q('#worker-plan').open")
        await self.cdp.reload()
        await self.wait("q('#worker-plan[open] .worker-plan-step[data-status=skipped]')?.checkVisibility() "
                        "&& q('#worker-plan-count').textContent === '2/3'")
        await assert_inline_plan()

    async def test_desktop_worker_recheck(self):
        await self.verify_worker_recheck(1440, 900, False)

    async def test_mobile_worker_recheck(self):
        await self.verify_worker_recheck(390, 844, True)

    async def verify_worker_recheck(self, width, height, mobile):
        (self.root / "worker-recheck-mode").touch()
        for mode in ("standard", "auto_all"):
            project = self.new_project("Sample " + mode)
            pid, parent = project["project"]["id"], project["coordinator"]["id"]
            self.api(f"/api/projects/{pid}", "PATCH", {"approval_mode": mode})
            (self.root / "connected").unlink(missing_ok=True)
            (self.root / "rechecks").unlink(missing_ok=True)
            await self.open(width, height, mobile=mobile, thread=parent)

            async def send(text):
                await self.fill("#composer-input", text)
                await self.click("#btn-send", touch=mobile)

            async def settled(condition):
                return await self.cdp.wait_for(f"""fetch('/api/projects/{pid}/threads').then(r => r.json()).then(
                  a => a.threads.length === 3 && a.threads.every(t => !t.is_running && t.status !== 'running') &&
                  ({condition}) && a.threads)""", timeout=30)

            async def parent_reply(text):
                # A worker can publish its new blocker before the parent has
                # received the report. Wait for the actual answer in chat.
                await self.cdp.wait_for(
                    f"document.querySelector('#messages-container').textContent.includes({json.dumps(text)})",
                    timeout=30)
                await self.cdp.wait_for(f"""fetch('/api/threads/{parent}').then(r => r.json()).then(
                  a => !a.thread.is_running && a.thread.status === 'idle')""", timeout=30)

            await send("Check sample connection")
            threads = await settled("a.threads.filter(t => t.pending_request).length === 2")
            workers = {t["title"]: t for t in threads if t["role"] == "worker"}
            target, other = workers["Check connection"], workers["Choose format"]
            first = target["pending_request"]["id"]
            prefix = "#" if mobile else "#worker-"
            for worker, kind, text in [(other, "clarification", "Which format?"),
                                       (target, "dependency", "indicator is green")]:
                self.assertEqual(worker["pending_request"]["owner"], "coordinator")
                self.assertEqual(worker["pending_request"]["kind"], kind)
                self.assertNotEqual(worker["status"], "waiting_user")
                await self.open(width, height, mobile=mobile, thread=worker["id"])
                for theme in ("light", "dark"):
                    await self.choose_theme(theme, via_js=True)
                    await self.wait(f"q('{prefix}attention-kind').textContent === 'Routed to Coordinator' && "
                                    f"q('{prefix}attention-question').textContent.includes('{text}') && "
                                    f"q('{prefix}attention-banner').checkVisibility() && "
                                    f"!q('{prefix}attention-reply').checkVisibility() && "
                                    "!q('.approval-card, button[data-decision], #attention-workers .thread-item')")
                    self.assertTrue(await self.cdp.eval_js(
                        "document.documentElement.scrollWidth <= innerWidth + 1"))
                    if directory := os.getenv("TERRACE_CAPTURE_RECHECK_DIR"):
                        shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
                        (Path(directory) / f"{width}-{mode}-{theme}-{worker['title']}.png").write_bytes(
                            base64.b64decode(shot["data"]))

            await self.open(width, height, mobile=mobile, thread=parent)
            await send("Check again")
            await parent_reply("Verification failed. The sample is still offline.")
            await settled("a.threads.some(t => t.pending_request?.question.startsWith('Still offline'))")
            current = self.api("/api/threads/" + target["id"])["thread"]
            self.assertNotEqual(current["pending_request"]["id"], first)
            (self.root / "connected").touch()
            await send("Connection ready")
            await parent_reply("Sample verified.")
            await settled("a.threads.filter(t => t.pending_request).length === 1")
            self.assertEqual((self.root / "rechecks").read_text().splitlines(), ["checked", "checked"])
            self.assertEqual(self.api("/api/threads/" + other["id"])["thread"]["pending_request"]["id"],
                             other["pending_request"]["id"])
            snapshot = self.api("/api/threads/" + target["id"])
            self.assertFalse(snapshot["approvals"])
            self.assertFalse(snapshot["queue"])
            self.assertFalse(any(m["role"] == "user" for m in snapshot["messages"]))
            await self.open(width, height, mobile=mobile, thread=other["id"])
            await self.fill(prefix + "composer-input", "Use plain text")
            await self.click(prefix + "btn-send", touch=mobile)
            await settled("a.threads.every(t => !t.pending_request)")
            await self.wait(f"!q('{prefix}attention-banner').checkVisibility() && "
                            f"q('{prefix}messages-container').textContent.includes('Format verified.')")
            await self.open(width, height, mobile=mobile, thread=parent)
            await send("Close samples")
            await parent_reply("Samples closed.")
            await settled("a.threads.every(t => t.role !== 'worker' || (t.status === 'resolved' && !t.pending_request))")

    def restore_legacy_request(self, worker):
        # Seed pre-upgrade inbox state only for direct-reply and dismissal tests.
        self.assertEqual(worker["pending_request"]["owner"], "coordinator")
        with closing(sqlite3.connect(self.data / "projects.db")) as database, database:
            database.execute("UPDATE thread_requests SET owner='user' WHERE id=?", (worker["pending_request"]["id"],))
            database.execute("UPDATE threads SET status='waiting_user' WHERE id=?", (worker["id"],))

    async def test_desktop_worker_handoff(self):
        await self.verify_worker_handoff(1440, 900)

    async def test_mobile_worker_handoff(self):
        await self.verify_worker_handoff(390, 844, mobile=True)

    async def test_ipad_worker_handoff(self):
        await self.verify_worker_handoff(820, 1180, mobile=True)

    async def verify_worker_handoff(self, width, height, *, mobile=False):
        (self.root / "handoff-mode").touch()
        project = self.new_project("Handoffs")
        pid = project["project"]["id"]
        coord = project["coordinator"]["id"]
        if not mobile:
            await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": """
                const fixture = window.handoffSocket = {};
                const OpenSocket = window.WebSocket;
                const schedule = window.setTimeout.bind(window);
                window.WebSocket = class extends OpenSocket {
                    constructor(url) {
                        const target = new URL(url);
                        if (fixture.reconnect) target.searchParams.set('epoch', 'expired-handoff-epoch');
                        super(target);
                        fixture.socket = this;
                        this.addEventListener('message', event => {
                            const frame = JSON.parse(event.data);
                            if (frame.type === 'ws.hello') fixture.hello = frame.data;
                        });
                    }
                };
                window.setTimeout = (handler, delay, ...args) => {
                    if (fixture.pause && (handler?.name === 'connectWs' || String(handler).includes('connectWs'))) {
                        fixture.reconnect = () => handler(...args);
                        return 0;
                    }
                    return schedule(handler, delay, ...args);
                };
            """})
        await self.open(width, height, mobile=mobile, thread=coord)
        if not mobile:
            await self.wait("handoffSocket.hello")
            title_before_handoff = await self.cdp.eval_js("document.title")
            await self.cdp.eval_js("handoffSocket.pause = true; handoffSocket.socket.close()")
            await self.wait("handoffSocket.reconnect && q('#conn-dot.err')")
        await self.fill("#composer-input", "Prepare our release draft")
        await self.click("#btn-send", touch=mobile)
        worker = await self.cdp.wait_for(f"""fetch('/api/projects/{pid}/threads').then(r => r.json()).then(
          a => a.threads.find(t => t.role === 'worker' && t.pending_request && !t.is_running))""")
        self.restore_legacy_request(worker)
        if mobile:
            await self.cdp.reload()
        if not mobile:
            self.assertEqual(await self.cdp.eval_js("document.title"), title_before_handoff)
            await self.cdp.eval_js("handoffSocket.pause = false; handoffSocket.reconnect()")
            await self.wait("handoffSocket.hello.resync_required && document.title === '(1) Terrace'")
            await self.visible("#attention-group")
            await self.click("#btn-project-switcher")
            await self.wait("q('.project-attention-count')?.textContent === '1'")
            await self.click("#btn-project-switcher")
        await self.wait("document.title === '(1) Terrace'")
        await self.wait("q('#attention-workers .thread-item')")
        threads = self.api(f"/api/projects/{pid}/threads")["threads"]
        worker = next(t for t in threads if t["role"] == "worker")
        wid = worker["id"]
        request = worker["pending_request"]
        source = request["source_message_id"]
        self.assertEqual(request["kind"], "clarification")

        # Wait for the real turn to settle, then explicitly read the question.
        await self.cdp.wait_for(f"""fetch('/api/threads/{wid}').then(r => r.json()).then(
          a => a.thread.status === 'waiting_user' && !a.thread.is_running)""")
        self.api(f"/api/threads/{wid}/read", "POST", {"message_id": source})
        await self.cdp.reload()
        await self.wait(f"location.hash === '#thread/{coord}' && document.title === '(1) Terrace'")

        async def show_sidebar():
            if width <= 760 and await self.cdp.eval_js("!document.querySelector('#sidebar').classList.contains('open')"):
                await self.open_phone_sidebar()
                await self.wait("q('#sidebar').classList.contains('open') && Math.abs(q('#sidebar').getBoundingClientRect().left) < 0.5")

        await show_sidebar()
        await self.visible("#attention-group")
        self.assertTrue(await self.cdp.eval_js("""Boolean(
            document.querySelector('#attention-group').compareDocumentPosition(
                document.querySelector('#worker-list')) & Node.DOCUMENT_POSITION_FOLLOWING)"""))
        await self.click("#btn-project-switcher", touch=mobile)
        await self.wait("q('.project-attention-count')?.textContent === '1'")
        await self.click("#btn-project-switcher", touch=mobile)
        input_box = "#worker-composer-input" if width >= 1024 else "#composer-input"
        send = "#worker-btn-send" if width >= 1024 else "#btn-send"
        banner = "#worker-attention-banner" if width >= 1024 else "#attention-banner"
        kind = "#worker-attention-kind" if width >= 1024 else "#attention-kind"
        question = "#worker-attention-question" if width >= 1024 else "#attention-question"
        messages = "#worker-messages-container" if width >= 1024 else "#messages-container"
        jump = "#worker-attention-jump" if width >= 1024 else "#attention-jump"
        await self.click(f'#attention-workers [data-thread-id="{wid}"] .attention-thread-link', touch=mobile)
        await self.wait(f"location.hash === '#thread/{wid}' && q('{question}').textContent === 'Which audience should the release draft address?'")
        if width < 1024:
            await self.visible("#btn-return-coordinator")
        else:
            await self.wait("q('#coordinator-pane').checkVisibility() && !q('#worker-btn-return-coordinator').checkVisibility()")
        await self.wait(f"q('{kind}').textContent === 'Question'")
        await self.wait(f"""(() => {{
          const q = document.querySelector('[data-msg-id="{source}"]');
          const box = document.querySelector('{messages}').getBoundingClientRect();
          return q && Math.abs(q.getBoundingClientRect().top - box.top - 12) <= 2;
        }})()""")
        await self.cdp.eval_js(f"document.querySelector('{messages}').scrollTop = 0")
        await self.click(jump, touch=mobile)
        await self.wait(f"""(() => {{
          const row = document.querySelector('[data-msg-id="{source}"]').getBoundingClientRect();
          const box = document.querySelector('{messages}').getBoundingClientRect();
          return Math.abs(row.top - box.top - 12) <= 2 && document.activeElement.id !== 'composer-input';
        }})()""")

        await self.wait("q('.forwarded-message .msg-bubble')?.textContent.trim() === 'Prepare our release draft'")
        await self.wait("q('.forwarded-label')?.textContent === 'Forwarded via Coordinator'")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('.coord-context-fold').open"))
        self.assertFalse(await self.cdp.eval_js("document.querySelector('.coord-context-fold .md-body').checkVisibility()"))
        await self.click(".coord-context-fold summary", touch=mobile)
        await self.wait("q('.coord-context-fold[open] .md-body')?.textContent.includes('Keep the internal release notes private.')")

        self.assertEqual(await self.cdp.eval_js(f"""(() => {{
          const root = document.documentElement;
          const box = document.querySelector('{messages}');
          return [root.scrollWidth - root.clientWidth, box.scrollWidth - box.clientWidth];
        }})()"""), [0, 0])

        if mobile:
            await show_sidebar()
            await self.toggle_language(touch=True)
            await self.wait("q('#attention-group-label').textContent === '需要你回复'")
            await self.wait(f"q('{kind}').textContent === '问题' && document.title === '(1) Terrace'")
            if await self.cdp.eval_js("document.querySelector('#sidebar').classList.contains('open')"):
                await self.click("#btn-close-sidebar", touch=True)

        await self.fill(input_box, "Keep it private")
        await self.click(send, touch=mobile)
        await self.wait(f"!q('{banner}').checkVisibility() && !document.title.startsWith('(1)')")
        if width < 1024:
            await self.click("#btn-return-coordinator", touch=mobile)
        await self.wait("q('#messages-container').textContent.includes('The worker kept our release draft private.')")
        final = self.api(f"/api/threads/{coord}")["messages"]
        outcomes = [
            block for m in final if m["role"] == "worker_report"
            for block in m["content"].split("\n\n---\n\n")
            if block.startswith(f'[Handoff {request["id"]}]') and "**completed**" in block
        ]
        self.assertEqual(len(outcomes), 1)
        self.assertNotIn("Keep the internal release notes private.", outcomes[0])
        self.assertFalse(self.api(f"/api/threads/{wid}")["thread"].get("pending_request"))

    @go_chrome_harness.with_sso
    async def test_worker_attention_notification_opens_other_project(self):
        (self.root / "publish-approval-mode").touch()
        current = self.new_project("Current")
        background = self.new_project("Background")
        current_id = current["coordinator"]["id"]
        background_id = background["coordinator"]["id"]
        # Stub the browser/OS boundary while exercising real WebSocket events
        # and cross-project navigation in the embedded Go app.
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": """
          window.deliveredNotifications = [];
          window.focusRequests = 0;
          window.Notification = class {
            static permission = 'default';
            static async requestPermission() { return this.permission = 'granted'; }
            constructor(title, options) { Object.assign(this, { title, options }); deliveredNotifications.push(this); }
            close() {}
          };
          document.hasFocus = () => false;
          window.focus = () => { window.focusRequests++; };
        """})
        await self.open(thread=current_id)
        await self.click("#btn-project-switcher")
        await self.click("#btn-attention-notifications")
        await self.wait("q('#btn-attention-notifications[aria-pressed=true]')")
        await self.click("#btn-project-switcher")
        self.api(f"/api/threads/{background_id}/messages", "POST", {"content": "Prepare release notes"})
        await self.wait("window.deliveredNotifications.length === 1 && document.title === '(1) Terrace'")
        await self.wait(f"location.hash === '#thread/{current_id}' && !q('#attention-group').checkVisibility()")
        await self.cdp.eval_js("window.deliveredNotifications[0].onclick()")
        await self.wait(f"""window.focusRequests === 1 && location.hash === '#thread/{background_id}' &&
          q('#attention-banner').checkVisibility() && q('#attention-approval .approval-card')?.checkVisibility() &&
          q('#attention-approval').textContent.includes('publish the example release notes')""")
        await self.cdp.eval_js("history.back()")
        await self.wait(f"location.hash === '#thread/{current_id}' && q('#active-thread-title').textContent === 'Coordinator'")
        self.assertEqual(await self.cdp.eval_js("window.deliveredNotifications.length"), 1)

    async def test_desktop_motion_transitions_and_live_sidebar_stability(self):
        project = self.new_project("Motion studio")
        pid = project["project"]["id"]
        coord = project["coordinator"]["id"]
        self.new_project("Motion archive")
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Steady indicator worker", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        async with self.websocket() as ws:
            self.set_reply("\n\n".join(f"Motion scroll paragraph {i}." for i in range(45)))
            self.api(f"/api/threads/{coord}/messages", "POST", {"content": "Seed long transcript"})
            await self.event(ws, "message.done", lambda d: d["thread_id"] == coord)

        await self.open(1440, 900, thread=coord)
        await self.visible("#coordinator-pane")
        self.assertFalse(await self.cdp.eval_js("Boolean(document.querySelector('#drawer'))"))
        await self.assert_swipe_layout(1440, 900)

        shell_motion = await self.cdp.eval_js("""(() => {
            const s = getComputedStyle(document.querySelector('#app'));
            return { prop: s.transitionProperty, dur: s.transitionDuration };
        })()""")
        self.assertNotIn("grid-template-columns", shell_motion["prop"])
        self.assertEqual(shell_motion["dur"], "0s")

        # Project Page opens as a popup modal without hiding chat panes, losing scroll position, or triggering grid reflow.
        await self.cdp.eval_js("document.querySelector('#messages-container').scrollTop = 240")
        before_scroll = await self.cdp.eval_js("document.querySelector('#messages-container').scrollTop")
        self.assertGreater(before_scroll, 100)
        await self.open_project_page_popup(pid)
        await self.wait("q('#project-page').checkVisibility() && !q('#coordinator-pane').hidden && q('#coordinator-pane').checkVisibility()")
        during_scroll = await self.cdp.eval_js("document.querySelector('#messages-container').scrollTop")
        self.assertEqual(during_scroll, before_scroll)
        await self.assert_swipe_layout(1440, 900)
        await self.click("#pp-tab-btn-library")
        await self.wait("q('#tab-library.active')?.checkVisibility()")
        await self.assert_swipe_layout(1440, 900)
        await self.close_project_page_popup()
        await self.wait("!q('#project-page').checkVisibility() && q('#coordinator-pane').checkVisibility()")
        after_scroll = await self.cdp.eval_js("document.querySelector('#messages-container').scrollTop")
        self.assertEqual(after_scroll, before_scroll)
        await self.assert_swipe_layout(1440, 900)

        # Standalone Diff modal uses GPU transitions and never intercepts clicks once closed.
        await self.click("#btn-header-more")
        await self.visible("#btn-open-diff")
        await self.click("#btn-open-diff")
        await self.visible("#modal-diff")
        diff_motion = await self.cdp.eval_js("""(() => {
            const bg = getComputedStyle(document.querySelector('#modal-diff'));
            const card = getComputedStyle(document.querySelector('#modal-diff .modal-card'));
            return { bgProp: bg.transitionProperty, cardProp: card.transitionProperty };
        })()""")
        self.assertIn("opacity", diff_motion["bgProp"])
        self.assertIn("opacity", diff_motion["cardProp"])
        self.assertIn("transform", diff_motion["cardProp"])
        await self.click("#modal-diff .modal-close")
        await self.wait("!q('#modal-diff').checkVisibility()")
        self.assertEqual(
            await self.cdp.eval_js("getComputedStyle(document.querySelector('#modal-diff')).pointerEvents"),
            "none",
        )
        await self.assert_swipe_layout(1440, 900)

        # Modal open/close uses GPU transitions and never intercepts clicks once closed.
        await self.click("#btn-new-project")
        await self.visible("#modal-project")
        modal_motion = await self.cdp.eval_js("""(() => {
            const bg = getComputedStyle(document.querySelector('#modal-project'));
            const card = getComputedStyle(document.querySelector('#modal-project .modal-card'));
            return { bgProp: bg.transitionProperty, cardProp: card.transitionProperty };
        })()""")
        self.assertIn("opacity", modal_motion["bgProp"])
        self.assertIn("opacity", modal_motion["cardProp"])
        self.assertIn("transform", modal_motion["cardProp"])
        await self.click("#modal-project .modal-close")
        await self.wait("!q('#modal-project').checkVisibility()")
        self.assertEqual(
            await self.cdp.eval_js("getComputedStyle(document.querySelector('#modal-project')).pointerEvents"),
            "none",
        )
        await self.click("#btn-new-project")
        await self.visible("#modal-project")
        await self.press("Escape", 27)
        await self.wait("!q('#modal-project').checkVisibility()")

        # Project switcher popover uses GPU transitions and never blocks sidebar clicks when closed.
        await self.click("#btn-project-switcher")
        await self.visible("#project-switcher-popover")
        popover_prop = await self.cdp.eval_js(
            "getComputedStyle(document.querySelector('#project-switcher-popover')).transitionProperty"
        )
        self.assertIn("opacity", popover_prop)
        self.assertIn("transform", popover_prop)
        await self.press("Escape", 27)
        await self.wait("!q('#project-switcher-popover').checkVisibility()")
        self.assertEqual(
            await self.cdp.eval_js("getComputedStyle(document.querySelector('#project-switcher-popover')).pointerEvents"),
            "none",
        )
        await self.assert_swipe_layout(1440, 900)

        # Floating scroll-to-bottom button reveals/hides smoothly and never intercepts clicks when hidden.
        await self.scroll_chat_to(0)
        await self.visible("#btn-scroll-bottom")
        scroll_btn_prop = await self.cdp.eval_js(
            "getComputedStyle(document.querySelector('#btn-scroll-bottom')).transitionProperty"
        )
        self.assertIn("opacity", scroll_btn_prop)
        self.assertIn("transform", scroll_btn_prop)
        await self.click("#btn-scroll-bottom")
        await self.wait("""(() => {
            const box = q('#messages-container');
            return box.scrollHeight - box.clientHeight - box.scrollTop <= 1 && !q('#btn-scroll-bottom').checkVisibility();
        })()""")
        self.assertEqual(
            await self.cdp.eval_js("getComputedStyle(document.querySelector('#btn-scroll-bottom')).pointerEvents"),
            "none",
        )
        await self.click("#composer-input")
        self.assertEqual(await self.cdp.eval_js("document.activeElement.id"), "composer-input")

        # Live sidebar updates reuse existing thread row and status-dot DOM nodes in place.
        await self.cdp.eval_js(f"""(() => {{
            window.__savedWorkerRow = document.querySelector('#worker-list [data-thread-id="{worker}"]');
            window.__savedWorkerDot = window.__savedWorkerRow?.querySelector('.status-dot');
        }})()""")
        async with self.websocket() as ws:
            self.api(f"/api/threads/{worker}", "PATCH", {"title": "Steady indicator worker v2"})
            await self.event(ws, "thread.updated", lambda d: d["thread"]["id"] == worker)
        await self.wait(
            f"q('#worker-list [data-thread-id=\"{worker}\"] .thread-name')?.textContent === 'Steady indicator worker v2'"
        )
        preserved = await self.cdp.eval_js(f"""(() => {{
            const row = document.querySelector('#worker-list [data-thread-id="{worker}"]');
            return {{
                sameRow: row === window.__savedWorkerRow,
                sameDot: row?.querySelector('.status-dot') === window.__savedWorkerDot,
            }};
        }})()""")
        self.assertEqual(preserved, {"sameRow": True, "sameDot": True})
        await self.assert_swipe_layout(1440, 900)

    async def test_mobile_motion_overlays_and_reduced_motion(self):
        project = self.new_project("Mobile motion")
        coord = project["coordinator"]["id"]
        async with self.websocket() as ws:
            self.set_reply("\n\n".join(f"Mobile scroll paragraph {i}." for i in range(45)))
            self.api(f"/api/threads/{coord}/messages", "POST", {"content": "Seed mobile transcript"})
            await self.event(ws, "message.done", lambda d: d["thread_id"] == coord)

        await self.open(390, 844, mobile=True, thread=coord)
        await self.assert_swipe_layout(390, 844)
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#sidebar-backdrop').checkVisibility()"))
        self.assertFalse(await self.cdp.eval_js("Boolean(document.querySelector('#drawer-backdrop'))"))

        # Mobile sidebar + synchronized backdrop fade open and close cleanly.
        await self.open_phone_sidebar()
        await self.wait(
            "q('#sidebar-backdrop.open')?.checkVisibility() && getComputedStyle(q('#sidebar-backdrop')).opacity === '1'"
        )
        sync_motion = await self.cdp.eval_js("""(() => {
            const sb = getComputedStyle(document.querySelector('#sidebar'));
            const bd = getComputedStyle(document.querySelector('#sidebar-backdrop'));
            return {
                sbProp: sb.transitionProperty, sbDur: sb.transitionDuration.split(',')[0].trim(),
                bdProp: bd.transitionProperty, bdDur: bd.transitionDuration.split(',')[0].trim(),
            };
        })()""")
        self.assertIn("transform", sync_motion["sbProp"])
        self.assertIn("opacity", sync_motion["bdProp"])
        self.assertEqual(sync_motion["sbDur"], sync_motion["bdDur"])
        await self.assert_swipe_layout(390, 844)

        await self.click("#btn-close-sidebar", touch=True)
        await self.wait("!q('#sidebar-backdrop').checkVisibility() && !q('#sidebar').classList.contains('open')")
        closed_pe = await self.cdp.eval_js("""({
            sidebar: getComputedStyle(document.querySelector('#sidebar')).pointerEvents,
            backdrop: getComputedStyle(document.querySelector('#sidebar-backdrop')).pointerEvents,
        })""")
        self.assertEqual(closed_pe, {"sidebar": "none", "backdrop": "none"})
        await self.click("#composer-input", touch=True)
        self.assertEqual(await self.cdp.eval_js("document.activeElement.id"), "composer-input")

        # Mobile Diff modal + backdrop open/close cleanly without click interception.
        await self.cdp.eval_js("document.activeElement.blur()")
        await self.click("#btn-header-more", touch=True)
        await self.visible("#btn-open-diff")
        await self.click("#btn-open-diff", touch=True)
        await self.wait(
            "q('#modal-diff').checkVisibility() && getComputedStyle(q('#modal-diff')).opacity === '1'"
        )
        await self.assert_swipe_layout(390, 844)
        await self.click("#modal-diff .modal-close", touch=True)
        await self.wait("!q('#modal-diff').checkVisibility()")
        await self.click("#composer-input", touch=True)
        self.assertEqual(await self.cdp.eval_js("document.activeElement.id"), "composer-input")

        # Emulate prefers-reduced-motion: reduce and verify durations collapse and interactions stay clean.
        await self.cdp.send("Emulation.setEmulatedMedia", {
            "features": [{"name": "prefers-reduced-motion", "value": "reduce"}],
        })
        reduced = await self.cdp.eval_js("""(() => {
            const parseMs = (val) => val.split(',').map((s) => {
                const t = s.trim();
                return t.endsWith('ms') ? parseFloat(t) : parseFloat(t) * 1000;
            });
            return ['#sidebar', '#sidebar-backdrop', '#modal-project', '#modal-project .modal-card',
                '#project-switcher-popover', '#btn-scroll-bottom'].map((sel) => ({
                sel,
                maxMs: Math.max(...parseMs(getComputedStyle(document.querySelector(sel)).transitionDuration)),
            }));
        })()""")
        for entry in reduced:
            self.assertLessEqual(entry["maxMs"], 1.0, entry)

        await self.open_phone_sidebar()
        await self.visible("#sidebar-backdrop.open")
        await self.click("#btn-new-project", touch=True)
        await self.visible("#modal-project")
        await self.click("#modal-project .modal-close", touch=True)
        await self.wait("!q('#modal-project').checkVisibility()")
        await self.click("#btn-close-sidebar", touch=True)
        await self.wait("!q('#sidebar-backdrop').checkVisibility()")

        await self.scroll_chat_to(0)
        await self.visible("#btn-scroll-bottom")
        await self.click("#btn-scroll-bottom", touch=True)
        await self.wait("""(() => {
            const box = q('#messages-container');
            return box.scrollHeight - box.clientHeight - box.scrollTop <= 1 && !q('#btn-scroll-bottom').checkVisibility();
        })()""")
        await self.assert_swipe_layout(390, 844)

    async def test_quickjump_wheel_and_keyboard_across_groups(self):
        project = self.new_project("Studio")
        other = self.new_project("Field notes")
        tid = project["coordinator"]["id"]
        for i in range(16):
            self.api(f"/api/projects/{project['project']['id']}/threads", "POST", {
                "title": f"Atlas design {i}", "workspace_mode": "shared", "auto_start": False,
            })
        for group, thread in (("local", tid), ("global", other["coordinator"]["id"])):
            self.seed_unread_transcript(thread, [
                (f"msg_{group}_{i}", "user", f"Atlas review {i}", []) for i in range(16)
            ])

        await self.open(1280, 720, thread=tid)
        await self.press("k", 75, modifiers=2)
        await self.fill("#quickjump-input", "Atlas")
        await self.wait("q('#quickjump-messages button') && q('#quickjump-global-results button')")
        await self.cdp.eval_js("""Promise.all(document.getAnimations().filter(a => a.effect.getTiming().iterations === 1)
            .map(a => a.finished.catch(() => {})))""")
        input_top = "document.querySelector('#quickjump-input').getBoundingClientRect().top"
        top = await self.cdp.eval_js(input_top)
        scroll = "document.querySelector('#quickjump-list').parentElement.scrollTop"
        for group in ("quickjump-list", "quickjump-messages", "quickjump-global-results"):
            row = f"#{group} .thread-item:first-child"
            await self.point_inside(row)
            before = await self.cdp.eval_js(scroll)
            await self.wheel_chat(240, row)
            await self.wait(f"{scroll} > {before}")
            self.assertEqual(await self.cdp.eval_js(input_top), top)
            await self.wait(f"q('#{group}').scrollHeight === q('#{group}').clientHeight")

        await self.wheel_chat(5000, ".quickjump-results")
        await self.wait("q('#quickjump-global-results button:last-child').getBoundingClientRect().bottom <= "
                        "q('.quickjump-results').getBoundingClientRect().bottom + 1")
        self.assertEqual(await self.cdp.eval_js(input_top), top)
        await self.fill("#quickjump-input", "Atlas design")
        await self.wait(f"{scroll} === 0")
        await self.press("ArrowUp", 38)
        await self.wait(f"{scroll} > 0")
        await self.press("ArrowDown", 40)
        await self.wait(f"{scroll} === 0")
        await self.press("Enter", 13)
        await self.wait("!q('#modal-quickjump').checkVisibility() && "
                        "q('#worker-active-thread-title').textContent.includes('Atlas design')")

    async def test_desktop_right_pane_nav_recents_and_global_search(self):
        (self.root / "reply.md").write_text("zephyrglobalneedle ready for 跨项目搜索验证.")
        (self.root / "release").touch()
        alpha = self.new_project("Alpha Studio")
        beta = self.api("/api/projects", "POST", {
            "name": "Beta Lab",
            "workspace_path": str(self.scan / "beta-lab"),
            "create_workspace": True,
            "init_git": True,
        })
        alpha_pid = alpha["project"]["id"]
        beta_pid = beta["project"]["id"]

        w_alpha_1 = self.api(f"/api/projects/{alpha_pid}/threads", "POST", {
            "title": "Alpha Design", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        w_alpha_2 = self.api(f"/api/projects/{alpha_pid}/threads", "POST", {
            "title": "Alpha Polish", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        w_alpha_res = self.api(f"/api/projects/{alpha_pid}/threads", "POST", {
            "title": "Alpha Archived", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        self.api(f"/api/threads/{w_alpha_res}/resolve", "POST", {})

        w_beta = self.api(f"/api/projects/{beta_pid}/threads", "POST", {
            "title": "Beta Billing Engine", "workspace_mode": "worktree", "auto_start": False,
        })["thread"]["id"]
        self.api(f"/api/threads/{w_beta}/messages", "POST", {"content": "Check billing logs"})

        # Wait until Beta's fake turn finishes so the FTS message index contains zephyrglobalneedle.
        deadline = time.monotonic() + 15
        while time.monotonic() < deadline:
            msgs = self.api(f"/api/threads/{w_beta}")["messages"]
            if any(m["role"] == "assistant" and m["status"] == "done" and "zephyrglobalneedle" in m["content"] for m in msgs):
                break
            time.sleep(0.05)

        await self.open(1440, 900, thread=w_alpha_1)
        await self.wait(
            "q('#coordinator-pane').checkVisibility() && q('#worker-pane').checkVisibility()"
            " && q('#worker-active-thread-title').textContent === 'Alpha Design'"
        )
        # Calm Coordinator top bar on desktop split view hides redundant badge & path subtitle.
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#coordinator-pane > .chat-header .role-badge').checkVisibility()"))
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#coordinator-pane .chat-subtitle').checkVisibility()"))

        # 1. Right-pane '<' thread switcher popover switches threads directly inside worker pane.
        await self.click("#btn-worker-threads")
        await self.wait(
            "q('#worker-threads-popover').checkVisibility()"
            f" && q('#worker-threads-list [data-thread-id=\"{w_alpha_1}\"]')?.classList.contains('active')"
            f" && !!q('#worker-threads-list [data-thread-id=\"{w_alpha_2}\"]')"
            f" && !!q('#worker-threads-list [data-thread-id=\"{w_alpha_res}\"]')"
            " && q('#btn-worker-popover-new').checkVisibility()"
        )
        await self.assert_swipe_layout(1440, 900)
        await self.click(f'#worker-threads-list [data-thread-id="{w_alpha_2}"]')
        await self.wait(
            "!q('#worker-threads-popover').checkVisibility()"
            " && q('#worker-active-thread-title').textContent === 'Alpha Polish'"
        )

        # 2. 'New thread' inside worker ⋯ menu opens New Worker Thread modal.
        await self.click("#worker-btn-header-more")
        await self.visible("#btn-worker-new-thread")
        await self.click("#btn-worker-new-thread")
        await self.wait("q('#modal-thread').checkVisibility()")
        await self.click("#modal-thread .modal-close")
        await self.wait("!q('#modal-thread').checkVisibility()")

        # 3. Maximize / Restore inside worker ⋯ menu expands worker pane over coordinator & splitter while keeping sidebar.
        split_width = await self.cdp.eval_js("document.querySelector('#worker-pane').offsetWidth")
        await self.click("#worker-btn-header-more")
        await self.visible("#btn-maximize-worker-pane")
        await self.click("#btn-maximize-worker-pane")
        await self.wait(
            "q('#app').classList.contains('is-worker-maximized')"
            " && !q('#coordinator-pane').checkVisibility()"
            " && !q('#conversation-splitter').checkVisibility()"
            " && q('#sidebar').checkVisibility()"
            " && q('#worker-pane').checkVisibility()"
            " && q('#btn-maximize-worker-pane').getAttribute('aria-pressed') === 'true'"
        )
        max_width = await self.cdp.eval_js("document.querySelector('#worker-pane').offsetWidth")
        self.assertGreater(max_width, split_width + 250)
        await self.assert_swipe_layout(1440, 900)

        # Switch worker thread while maximized via '<' popover — stays maximized!
        await self.click("#btn-worker-threads")
        await self.visible("#worker-threads-popover")
        await self.click(f'#worker-threads-list [data-thread-id="{w_alpha_1}"]')
        await self.wait(
            "q('#worker-active-thread-title').textContent === 'Alpha Design'"
            " && q('#app').classList.contains('is-worker-maximized')"
            " && !q('#coordinator-pane').checkVisibility()"
        )

        # Escape restores side-by-side split view (without closing worker pane).
        await self.press("Escape", 27)
        await self.wait(
            "!q('#app').classList.contains('is-worker-maximized')"
            " && q('#coordinator-pane').checkVisibility()"
            " && q('#conversation-splitter').checkVisibility()"
            " && q('#worker-pane').checkVisibility()"
            " && q('#btn-maximize-worker-pane').getAttribute('aria-pressed') === 'false'"
        )
        await self.assert_swipe_layout(1440, 900)

        # 4. Left-sidebar cross-project Recents starts collapsed by default, expands on click,
        # persists toggle preference across reload, and jumps across projects when clicked.
        await self.wait(
            "q('#recents-section').checkVisibility()"
            " && !q('#recents-section').open"
            " && !q('#recents-list').checkVisibility()"
            f" && !!q('#recents-list [data-thread-id=\"{w_beta}\"]')"
        )
        self.assertIsNone(await self.cdp.eval_js("localStorage.getItem('terrace_recents_open')"))
        await self.click("#recents-section > summary")
        await self.wait(
            "q('#recents-section[open]')"
            " && localStorage.getItem('terrace_recents_open') === '1'"
            f" && q('#recents-list [data-thread-id=\"{w_beta}\"]')?.checkVisibility()"
            f" && q('#recents-list [data-thread-id=\"{w_beta}\"] .recent-project-tag').textContent === 'Beta Lab'"
            f" && !!q('#recents-list [data-thread-id=\"{w_beta}\"] svg.recent-mode-ico')"
        )
        await self.click(f'#recents-list [data-thread-id="{w_beta}"]')
        await self.wait(
            "q('#project-switcher-name').textContent === 'Beta Lab'"
            " && q('#worker-active-thread-title').textContent === 'Beta Billing Engine'"
            " && q('#worker-messages-container').textContent.includes('zephyrglobalneedle')"
        )
        await self.assert_swipe_layout(1440, 900)

        # Reload preserves the user's explicit expand choice, then collapsing persists across reload too.
        await self.cdp.reload()
        await self.wait(
            "q('#conn-dot.ok')"
            " && q('#recents-section').checkVisibility()"
            " && q('#recents-section[open]')"
            " && q('#recents-list').checkVisibility()"
        )
        await self.click("#recents-section > summary")
        await self.wait(
            "!q('#recents-section').open"
            " && !q('#recents-list').checkVisibility()"
            " && localStorage.getItem('terrace_recents_open') === '0'"
        )
        await self.cdp.reload()
        await self.wait(
            "q('#conn-dot.ok')"
            " && q('#recents-section').checkVisibility()"
            " && !q('#recents-section').open"
            " && !q('#recents-list').checkVisibility()"
        )
        await self.assert_swipe_layout(1440, 900)

        # 5. Sidebar Search trigger -> Global Cross-Project Quick Jump (thread match + message match across projects).
        await self.click("#btn-sidebar-search")
        await self.wait("q('#modal-quickjump').checkVisibility() && document.activeElement === q('#quickjump-input')")
        await self.fill("#quickjump-input", "Alpha Design")
        await self.wait(
            "q('#quickjump-global-section').checkVisibility()"
            f" && !!q('#quickjump-global-results [data-global-thread-id=\"{w_alpha_1}\"]')"
            f" && q('#quickjump-global-results [data-global-thread-id=\"{w_alpha_1}\"] .quickjump-project-pill').textContent === 'Alpha Studio'"
        )
        await self.click(f'#quickjump-global-results [data-global-thread-id="{w_alpha_1}"]')
        await self.wait(
            "!q('#modal-quickjump').checkVisibility()"
            " && q('#project-switcher-name').textContent === 'Alpha Studio'"
            " && q('#worker-active-thread-title').textContent === 'Alpha Design'"
        )

        # Search for cross-project message content (English FTS5 hit in Beta Lab) from Alpha Studio.
        await self.click("#btn-sidebar-search")
        await self.visible("#modal-quickjump")
        await self.fill("#quickjump-input", "zephyrglobalneedle")
        await self.wait(
            "q('#quickjump-global-section').checkVisibility()"
            f" && !!q('#quickjump-global-results [data-thread-id=\"{w_beta}\"][data-global-message-id]')"
        )
        await self.click(f'#quickjump-global-results [data-thread-id="{w_beta}"][data-global-message-id]')
        await self.wait(
            "!q('#modal-quickjump').checkVisibility()"
            " && q('#project-switcher-name').textContent === 'Beta Lab'"
            " && q('#worker-active-thread-title').textContent === 'Beta Billing Engine'"
            " && q('#worker-messages-container').textContent.includes('zephyrglobalneedle')"
        )

        # Verify ZH localization renders cleanly with zero overflow.
        await self.cdp.eval_js("window.TerraceI18n.setLang('zh')")
        await self.wait(
            "q('#btn-sidebar-search .sidebar-search-label').textContent === '搜索'"
            " && q('#recents-label').textContent === '最近线程'"
            " && q('#btn-maximize-worker-pane').title === '最大化工作窗格'"
        )
        await self.assert_swipe_layout(1440, 900)

    async def test_mobile_sidebar_search_and_recents(self):
        (self.root / "reply.md").write_text("Mobile cross-project reply.")
        (self.root / "release").touch()
        alpha = self.new_project("Mobile Alpha")
        beta = self.api("/api/projects", "POST", {
            "name": "Mobile Beta",
            "workspace_path": str(self.scan / "mobile-beta"),
            "create_workspace": True,
            "init_git": True,
        })
        alpha_pid = alpha["project"]["id"]
        beta_pid = beta["project"]["id"]

        w_alpha = self.api(f"/api/projects/{alpha_pid}/threads", "POST", {
            "title": "Alpha Mobile Task", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        w_beta = self.api(f"/api/projects/{beta_pid}/threads", "POST", {
            "title": "Beta Mobile Task", "workspace_mode": "worktree", "auto_start": False,
        })["thread"]["id"]

        await self.open(390, 844, mobile=True, thread=w_alpha)
        await self.wait("q('#active-thread-title').textContent === 'Alpha Mobile Task'")
        # Desktop-only right-pane navigation buttons stay hidden on narrow mobile viewports.
        for hidden_id in ("#btn-worker-threads", "#btn-worker-new-thread", "#btn-maximize-worker-pane", "#btn-close-worker-pane"):
            self.assertFalse(await self.cdp.eval_js(f"document.querySelector({json.dumps(hidden_id)}).checkVisibility()"), hidden_id)
        await self.assert_swipe_layout(390, 844)

        # Open mobile sidebar -> cross-project Recents starts collapsed, expands on tap, and jumps cleanly to Mobile Beta.
        await self.open_phone_sidebar()
        await self.wait(
            "q('#btn-sidebar-search').checkVisibility()"
            " && q('#recents-section').checkVisibility()"
            " && !q('#recents-section').open"
            " && !q('#recents-list').checkVisibility()"
            f" && !!q('#recents-list [data-thread-id=\"{w_beta}\"]')"
        )
        self.assertIsNone(await self.cdp.eval_js("localStorage.getItem('terrace_recents_open')"))
        await self.assert_swipe_layout(390, 844)
        await self.click("#recents-section > summary", touch=True)
        await self.wait(
            "q('#recents-section[open]')"
            " && localStorage.getItem('terrace_recents_open') === '1'"
            f" && q('#recents-list [data-thread-id=\"{w_beta}\"]')?.checkVisibility()"
        )
        await self.assert_swipe_layout(390, 844)
        await self.click(f'#recents-list [data-thread-id="{w_beta}"]', touch=True)
        await self.wait(
            "!q('#sidebar.open')"
            " && q('#project-switcher-name').textContent === 'Mobile Beta'"
            " && q('#active-thread-title').textContent === 'Beta Mobile Task'"
        )
        await self.assert_swipe_layout(390, 844)

        # Open mobile sidebar -> tap Search -> global search jumps back to Alpha Mobile Task.
        await self.open_phone_sidebar()
        await self.click("#btn-sidebar-search", touch=True)
        await self.wait("q('#modal-quickjump').checkVisibility() && !q('#sidebar.open')")
        await self.fill("#quickjump-input", "Alpha Mobile")
        await self.wait(
            "q('#quickjump-global-section').checkVisibility()"
            f" && !!q('#quickjump-global-results [data-global-thread-id=\"{w_alpha}\"]')"
        )
        await self.assert_swipe_layout(390, 844)
        await self.click(f'#quickjump-global-results [data-global-thread-id="{w_alpha}"]', touch=True)
        await self.wait(
            "!q('#modal-quickjump').checkVisibility()"
            " && q('#project-switcher-name').textContent === 'Mobile Alpha'"
            " && q('#active-thread-title').textContent === 'Alpha Mobile Task'"
        )
        await self.assert_swipe_layout(390, 844)

    async def test_coordinator_default_steer_and_queue_project_config(self):
        project = self.new_project("Coord Steer Config")
        pid = project["project"]["id"]
        cid = project["coordinator"]["id"]
        self.assertEqual(project["project"]["coordinator_running_mode"], "steer")

        await self.open(1440, 900, thread=cid)

        # 1. Default project mode is "steer": running Coordinator hides #btn-steer, styles #btn-send as steer (not .is-queue-mode),
        #    and plain Enter / #btn-send click both immediately steer the active turn!
        self.set_reply("First Coordinator turn finished.", hold=True)
        async with self.websocket() as ws:
            await self.fill("#composer-input", "Start initial coordinator turn")
            await self.click("#btn-send")
            await self.wait(
                "q('.msg-wrap.is-streaming') && q('#btn-stop')?.checkVisibility() && "
                "!q('#btn-steer')?.checkVisibility() && "
                "!q('#btn-send')?.classList.contains('is-queue-mode') && "
                "q('#btn-send')?.classList.contains('is-steer-mode') && "
                "q('#btn-send')?.title === window.TerraceI18n.t('composer.steerSendTitle')"
            )

            self.set_reply("Steered via Enter finished.", hold=True)
            await self.fill("#composer-input", "Steer via Enter")
            await self.press("Enter", 13)
            interrupted = await self.event(ws, "message.done", lambda d: (
                d["thread_id"] == cid and d["message"]["status"] == "interrupted"
            ))
            self.assertEqual(interrupted["message"]["status"], "interrupted")
            steered_user = await self.event(ws, "message.created", lambda d: (
                d["thread_id"] == cid and d["message"]["role"] == "user" and d["message"]["content"] == "Steer via Enter"
            ))
            self.assertEqual(steered_user["message"]["content"], "Steer via Enter")
            await self.wait(
                "val('#composer-input') === '' && "
                "q('#composer-queue').classList.contains('hidden') && "
                "q('.msg-wrap.is-streaming') && !q('#btn-steer')?.checkVisibility()"
            )

            # Clicking #btn-send while running also immediately steers!
            self.set_reply("Steered via Send button finished.", hold=True)
            await self.fill("#composer-input", "Steer via Send click")
            await self.click("#btn-send")
            interrupted2 = await self.event(ws, "message.done", lambda d: (
                d["thread_id"] == cid and d["message"]["status"] == "interrupted"
            ))
            self.assertEqual(interrupted2["message"]["status"], "interrupted")
            steered_user2 = await self.event(ws, "message.created", lambda d: (
                d["thread_id"] == cid and d["message"]["role"] == "user" and d["message"]["content"] == "Steer via Send click"
            ))
            self.assertEqual(steered_user2["message"]["content"], "Steer via Send click")
            (self.root / "release").touch()
            done = await self.event(ws, "message.done", lambda d: (
                d["thread_id"] == cid and d["message"]["status"] == "done"
            ))
            self.assertEqual(done["message"]["content"], "Steered via Send button finished.")
            await self.wait("!q('#btn-stop')?.checkVisibility() && q('#composer-queue').classList.contains('hidden')")

        # 2. Switch #pp-coord-running-mode to "queue" in Project Settings: instant-saves without clicking Save Project and persists across reload!
        await self.open_project_page_popup(pid)
        await self.click("#pp-tab-btn-settings")
        await self.visible("#pp-coord-running-mode")
        await self.wait(
            "q('#pp-coord-running-mode').value === 'steer' && "
            "q('#pp-coord-running-mode-help').textContent.includes('steers')"
        )
        await self.cdp.eval_js("""(() => {
            const sel = document.querySelector('#pp-coord-running-mode');
            sel.value = 'queue';
            sel.dispatchEvent(new Event('change', { bubbles: true }));
        })()""")
        await self.wait(
            "q('#pp-coord-running-mode-help').textContent.includes('queues') && "
            "q('#toast-container').textContent.includes('Coordinator mode updated')"
        )
        self.assertEqual(self.api(f"/api/projects/{pid}")["project"]["coordinator_running_mode"], "queue")
        await self.close_project_page_popup()

        # Reload page without clicking Save Project; "queue" setting must persist.
        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && q('#composer-input')?.checkVisibility()")
        await self.open_project_page_popup(pid)
        await self.click("#pp-tab-btn-settings")
        await self.wait("q('#pp-coord-running-mode')?.value === 'queue'")
        await self.close_project_page_popup()

        # 3. With "queue" configured: running Coordinator hides inactive Send/Steer while empty, reveals #btn-steer + .is-queue-mode when typing, and Enter queues into #composer-queue!
        self.set_reply("Queue-mode first turn done.", hold=True)
        await self.fill("#composer-input", "Run in queue mode")
        await self.click("#btn-send")
        await self.wait(
            "q('.msg-wrap.is-streaming') && q('#btn-stop')?.checkVisibility() && "
            "!q('#btn-steer')?.checkVisibility() && !q('#btn-send')?.checkVisibility() && "
            "!q('#btn-steer')?.classList.contains('hidden') && "
            "q('#btn-send')?.classList.contains('is-queue-mode') && "
            "!q('#btn-send')?.classList.contains('is-steer-mode') && "
            "q('#btn-send')?.title === window.TerraceI18n.t('composer.queueTitle')"
        )
        await self.fill("#composer-input", "Queued via Enter")
        await self.wait("q('#btn-steer')?.checkVisibility() && q('#btn-send')?.checkVisibility()")
        await self.press("Enter", 13)
        await self.wait(
            "q('#composer-queue .queue-preview')?.textContent === 'Queued via Enter' && "
            "val('#composer-input') === ''"
        )
        self.assertEqual(len(self.api(f"/api/threads/{cid}/queue")["queue"]), 1)

        # 4. Switch back to "steer" mid-turn: immediately restores steer UX while keeping existing #composer-queue visible!
        await self.open_project_page_popup(pid)
        await self.click("#pp-tab-btn-settings")
        await self.visible("#pp-coord-running-mode")
        await self.cdp.eval_js("""(() => {
            const sel = document.querySelector('#pp-coord-running-mode');
            sel.value = 'steer';
            sel.dispatchEvent(new Event('change', { bubbles: true }));
        })()""")
        await self.wait("q('#pp-coord-running-mode-help').textContent.includes('steers')")
        deadline = time.monotonic() + 5.0
        while self.api(f"/api/projects/{pid}")["project"]["coordinator_running_mode"] != "steer":
            if time.monotonic() >= deadline:
                self.fail("Expected coordinator_running_mode to revert to 'steer'")
            await asyncio.sleep(0.05)
        await self.close_project_page_popup()
        await self.wait(
            "q('#btn-stop')?.checkVisibility() && "
            "!q('#btn-steer')?.checkVisibility() && "
            "q('#btn-steer')?.classList.contains('hidden') && "
            "!q('#btn-send')?.classList.contains('is-queue-mode') && "
            "q('#btn-send')?.classList.contains('is-steer-mode') && "
            "q('#composer-queue .queue-preview')?.textContent === 'Queued via Enter'"
        )
        # Release held turn so first + queued follow-up both complete cleanly.
        self.set_reply("All queued Coordinator turns done.", hold=False)
        await self.wait("!q('#btn-stop')?.checkVisibility() && q('#composer-queue').classList.contains('hidden')")

    async def test_worker_default_steer_in_queue_project(self):
        pid = self.new_project("Worker steering")["project"]["id"]
        self.api(f"/api/projects/{pid}", "PATCH", {"coordinator_running_mode": "queue"})
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Steer worker check", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        await self.open(1440, 900, thread=worker)
        self.set_reply("Worker turn done.", hold=True)
        self.addCleanup((self.root / "release").touch)
        await self.fill("#worker-composer-input", "Run worker")
        await self.click("#worker-btn-send")
        await self.wait(
            "q('#worker-btn-stop')?.checkVisibility() && "
            "!q('#worker-btn-steer')?.checkVisibility() && !q('#worker-btn-send')?.checkVisibility() && "
            "q('#worker-composer-input')?.dataset.i18nPlaceholder === 'composer.placeholderRunning'"
        )
        async with self.websocket() as ws:
            for action in ("Enter", "click"):
                text = f"Steer worker via {action}"
                await self.fill("#worker-composer-input", text)
                await self.wait(
                    "q('#worker-btn-steer').classList.contains('hidden') && !q('#worker-btn-steer').checkVisibility() && "
                    "q('#worker-btn-send').checkVisibility() && !q('#worker-btn-send').disabled && "
                    "!q('#worker-btn-send').classList.contains('is-queue-mode') && "
                    "q('#worker-btn-send').classList.contains('is-steer-mode') && "
                    "q('#worker-btn-send').title === window.TerraceI18n.t('composer.steerSendTitle')"
                )
                if action == "Enter":
                    await self.press("Enter", 13)
                else:
                    await self.click("#worker-btn-send")
                # The follow-up must reach the transcript before the held turn is released.
                await self.event(ws, "message.created", lambda d: (
                    d["thread_id"] == worker and d["message"]["role"] == "user" and d["message"]["content"] == text
                ))
                await self.wait("!val('#worker-composer-input') && q('#worker-btn-stop').checkVisibility() && "
                                "q('#worker-composer-queue').classList.contains('hidden')")
                self.assertEqual(self.api(f"/api/threads/{worker}/queue")["queue"], [])
        (self.root / "release").touch()
        await self.wait("!q('#worker-btn-stop')?.checkVisibility() && q('#worker-btn-send')?.checkVisibility()")

    @go_chrome_harness.with_sso
    async def test_sidebar_turn_indicators(self):
        project = self.new_project("Field guide")
        pid, coord = project["project"]["id"], project["coordinator"]["id"]
        self.api(f"/api/projects/{pid}", "PATCH", {"theme_color": "pine"})

        def worker(title):
            return self.api(f"/api/projects/{pid}/threads", "POST", {
                "title": title, "workspace_mode": "shared", "auto_start": False,
            })["thread"]["id"]

        def submit(tid, content):
            self.api(f"/api/threads/{tid}/messages", "POST", {"content": content})

        def dot(tid, status):
            return f'#sidebar [data-thread-id="{tid}"] .status-dot.{status}'

        done, failed = worker("Edit page titles"), worker("Check image links")
        waiting = self.api(f"/api/projects/{pid}/coordinators", "POST", {"title": "Release notes"})["thread"]["id"]
        working = worker("Review page layout")
        # The browser observes real thread updates from the disposable server.
        await self.open(thread=coord)
        self.set_reply("Page titles are ready for review.")
        submit(done, "Edit the page titles.")
        await self.visible(dot(done, "done"))
        self.set_error("The image index could not be loaded.")
        submit(failed, "Check the image links.")
        await self.visible(dot(failed, "error"))
        mode = self.root / "publish-approval-mode"
        mode.touch()
        submit(waiting, "Request a synthetic publish")
        await self.visible(dot(waiting, "waiting_user"))
        mode.unlink()
        self.set_reply("Reviewing the page layout.", hold=True, stream=True)
        submit(working, "Review the page layout.")
        await self.visible(dot(working, "running"))
        await self.visible("#project-switcher-status .work-orb-svg")
        states = {working: "running", waiting: "waiting_user", done: "done", failed: "error"}
        output = os.environ.get("TERRACE_SIDEBAR_STATE_SHOT_DIR")
        for device, lang, width, height in (("desktop", "en", 1440, 900), ("mobile", "zh", 390, 844)):
            mobile = device == "mobile"
            await self.cdp.set_viewport(width, height, mobile=mobile)
            if mobile:
                await self.cdp.eval_js("document.getElementById('btn-lang').click()")
                await self.open_phone_sidebar()
            for theme in ("light", "dark"):
                await self.choose_theme(theme, via_js=True)
                for tid, status in states.items():
                    selector = dot(tid, status)
                    await self.visible(selector)
                    await self.wait(f"""(() => {{
                        const dot = q({json.dumps(selector)}), rect = dot.getBoundingClientRect();
                        return window.TerraceI18n.getLang() === {json.dumps(lang)} &&
                            dot.title === window.TerraceI18n.t('status.{status}') &&
                            dot.getAttribute('role') === 'img' && dot.getAttribute('aria-label') === dot.title &&
                            document.elementFromPoint(rect.x + rect.width/2, rect.y + rect.height/2) === dot;
                    }})()""")
                styles = await self.cdp.eval_js(f"""(() => {{
                    const live = document.querySelector({json.dumps(dot(working, "running"))});
                    const ready = document.querySelector({json.dumps(dot(done, "done"))});
                    return [getComputedStyle(live).boxShadow, live.getBoundingClientRect().width,
                            ...Array.from(live.querySelectorAll('.work-orb-dot'), c => getComputedStyle(c).animationName),
                            getComputedStyle(ready).backgroundColor,
                            getComputedStyle(ready, '::before').borderTopStyle];
                }})()""")
                self.assertEqual(styles, ["none", 7, "workOrbDotA", "workOrbDotB", "rgba(0, 0, 0, 0)", "solid"])
                if output:
                    Path(output).mkdir(parents=True, exist_ok=True)
                    shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
                    (Path(output) / f"{device}-{theme}.png").write_bytes(base64.b64decode(shot["data"]))

        await self.cdp.send("Emulation.setEmulatedMedia", {"features": [
            {"name": "prefers-reduced-motion", "value": "reduce"},
        ]})
        await self.wait(f"getComputedStyle(q('{dot(working, 'running')} .work-orb-dot-a')).animationName === 'none'")
        await self.wait(f"getComputedStyle(q('{dot(working, 'running')} .work-orb-dot-b')).display === 'none'")
        await self.wait(f"getComputedStyle(q('{dot(working, 'running')}')).boxShadow === 'none'")
        self.api(f"/api/threads/{working}/cancel", "POST")
        await self.visible(dot(working, "interrupted"))
        self.assertEqual(self.api(f"/api/threads/{working}")["thread"]["status"], "idle")
        self.cdp._page_loaded.clear()
        await self.cdp.send("Page.reload", {"ignoreCache": True})
        await asyncio.wait_for(self.cdp._page_loaded.wait(), timeout=10)
        await self.wait("q('#conn-dot.ok')")
        await self.open_phone_sidebar()
        await self.visible(dot(working, "interrupted"))
        # Completed coordinators share the quiet mark when their turn returns to idle.
        self.set_reply("The guide updates are ready.", hold=True)
        submit(coord, "Summarize the guide updates.")
        await self.visible(dot(coord, "running"))
        (self.root / "release").touch()
        await self.visible(dot(coord, "done"))

    async def test_desktop_idle_and_finished_turn_marks(self):
        project = self.new_project("Design review")
        pid, coord = project["project"]["id"], project["coordinator"]["id"]

        def worker(title):
            return self.api(f"/api/projects/{pid}/threads", "POST", {
                "title": title, "workspace_mode": "shared", "auto_start": False,
            })["thread"]["id"]

        idle, done, live = worker("Cover layout"), worker("Type samples"), worker("Page proofs")
        self.set_reply("The type samples are ready for review.")
        await self.open(1280, 800, thread=coord)
        self.api(f"/api/threads/{done}/messages", "POST", {"content": "Review the type samples."})
        await self.visible(f'#worker-list [data-thread-id="{done}"] .done')
        self.set_reply(f"[Type samples](thread://{done}) are ready. [Cover layout](thread://{idle}) is next.")
        self.api(f"/api/threads/{coord}/messages", "POST", {"content": "Which material is ready to review?"})
        ref = f'#messages-container .thread-ref-link[data-jump-thread="{done}"] .status-dot.done'
        await self.visible(ref)
        self.set_reply("Checking the page proofs.", hold=True, stream=True)
        self.api(f"/api/threads/{live}/messages", "POST", {"content": "Check the page proofs."})
        running = f'#worker-list [data-thread-id="{live}"] .running'
        await self.visible(running)
        await self.cdp.send("Emulation.setEmulatedMedia", {"features": [
            {"name": "prefers-reduced-motion", "value": "reduce"},
        ]})
        await self.choose_theme("light", via_js=True)
        for accent in ("stone", "rose"):
            self.api(f"/api/projects/{pid}", "PATCH", {"theme_color": accent})
            await self.wait(f"document.documentElement.dataset.projectAccent === '{accent}'")
            await self.wait(f"""(() => {{
                const dot = q('{running}');
                const ball = getComputedStyle(dot.querySelector('.work-orb-dot-a'));
                // Stone uses different colors for the project swatch and the active accent.
                const color = document.createElement('canvas').getContext('2d');
                color.fillStyle = ball.fill;
                return ball.animationName === 'none' && getComputedStyle(dot).boxShadow === 'none'
                    && color.fillStyle === getComputedStyle(dot).getPropertyValue('--accent').trim();
            }})()""")

        output = os.environ.get("TERRACE_TURN_POLISH_SHOT_DIR")
        for theme, lang, coord_label, worker_label in (
            ("light", "en", "Turn finished", "Ready for review"),
            ("dark", "zh", "本轮已完成", "待审核"),
        ):
            await self.choose_theme(theme, via_js=True)
            if lang == "zh":
                await self.cdp.eval_js("document.getElementById('btn-lang').click()")
            for tid, status, label in ((coord, "done", coord_label), (done, "done", worker_label),
                                       (idle, "idle", "Idle" if lang == "en" else "空闲")):
                mark = f'#sidebar [data-thread-id="{tid}"] .status-dot.{status}'
                await self.visible(mark)
                await self.wait(f"q('{mark}').title === {json.dumps(label)} && q('{mark}').getAttribute('aria-label') === q('{mark}').title")
            await self.wait(f"q('{ref}').title === {json.dumps(worker_label)}")
            geometry = await self.cdp.eval_js(f"""(() => {{
                const rect = node => node.getBoundingClientRect();
                const rows = [{json.dumps(done)}, {json.dumps(idle)}].map(id => {{
                    const row = document.querySelector('#worker-list [data-thread-id="' + id + '"]');
                    const dot = rect(row.querySelector('.status-dot'));
                    return {{titleX: rect(row.querySelector('.thread-name')).left,
                             metaX: rect(row.querySelector('.thread-details')).left, size: [dot.width, dot.height]}};
                }});
                const refs = [{json.dumps(done)}, {json.dumps(idle)}].map(id => {{
                    const mark = document.querySelector('#messages-container .thread-ref-link[data-jump-thread="' + id + '"] .status-dot');
                    const dot = rect(mark);
                    const ring = id === {json.dumps(done)} ? getComputedStyle(mark, '::before') : null;
                    const top = dot.top + (ring ? parseFloat(ring.top) : 0);
                    const bottom = dot.bottom - (ring ? parseFloat(ring.bottom) : 0);
                    return {{centerY: (top + bottom) / 2, diameter: bottom - top, size: [dot.width, dot.height]}};
                }});
                return {{dpr: devicePixelRatio, rows, refs}};
            }})()""")
            self.assertEqual(geometry["dpr"], 1)
            finished, idle_row = geometry["rows"]
            self.assertEqual(finished["titleX"], idle_row["titleX"], geometry)
            for row in geometry["rows"]:
                self.assertEqual(row["size"], [7, 7], geometry)
                self.assertEqual(row["titleX"], row["metaX"], geometry)
            finished_ref, idle_ref = geometry["refs"]
            self.assertEqual(finished_ref["diameter"], 8, geometry)
            self.assertEqual(finished_ref["centerY"], idle_ref["centerY"], geometry)
            for link in geometry["refs"]:
                self.assertEqual(link["size"], [6, 6], geometry)
            if output:
                Path(output).mkdir(parents=True, exist_ok=True)
                shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
                (Path(output) / f"desktop-1x-{theme}.png").write_bytes(base64.b64decode(shot["data"]))
        (self.root / "release").touch()

    async def test_desktop_split_sidebar_keeps_visible_panes_selected(self):
        project = self.new_project("Split sidebar focus")
        pid = project["project"]["id"]
        coord = project["coordinator"]["id"]
        worker_a = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Audit sidebar highlight", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        worker_b = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Background doc cleanup", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]

        screenshot_dir = os.environ.get("TERRACE_SPLIT_SIDEBAR_SHOT_DIR")
        if screenshot_dir:
            Path(screenshot_dir).mkdir(parents=True, exist_ok=True)

        async def save_shot(name: str) -> None:
            if not screenshot_dir:
                return
            await self.cdp.eval_js("document.fonts.ready.then(() => true)")
            await asyncio.sleep(0.18)
            shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (Path(screenshot_dir) / f"{name}.png").write_bytes(base64.b64decode(shot["data"]))

        async def set_theme(theme: str) -> None:
            current = await self.cdp.eval_js("document.documentElement.dataset.theme")
            if current != theme:
                await self.choose_theme(theme, via_js=True)
                await self.wait(f"document.documentElement.dataset.theme === {json.dumps(theme)}")

        async def clear_hover() -> None:
            await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": 1, "y": 1})

        light_bg = "rgb(255, 255, 255)"
        transparent_bg = "rgba(0, 0, 0, 0)"

        async def item_state(tid: str, expected_bg: str) -> dict:
            return await self.cdp.wait_for(f"""(() => {{
                const el = document.querySelector('.thread-item[data-thread-id={json.dumps(tid)}]');
                if (!el) return null;
                const cs = getComputedStyle(el);
                if (cs.backgroundColor !== {json.dumps(expected_bg)} || el.getAnimations().length) return null;
                const name = el.querySelector('.thread-name');
                return {{
                    active: el.classList.contains('active'),
                    open: el.classList.contains('is-open-thread'),
                    bg: cs.backgroundColor,
                    border: cs.borderTopColor,
                    shadow: cs.boxShadow,
                    weight: name ? getComputedStyle(name).fontWeight : '',
                }};
            }})()""")

        await self.open(1440, 900, mobile=False, thread=coord)
        await self.wait(
            "q('#coordinator-pane').checkVisibility() && !q('#worker-pane').checkVisibility()"
            f" && !!q('#worker-list [data-thread-id=\"{worker_a}\"]')"
        )
        await set_theme("light")
        await clear_hover()

        # Single-pane desktop (only Coordinator open): Coordinator is active, neither worker is selected.
        coord_only = await item_state(coord, light_bg)
        wa_closed = await item_state(worker_a, transparent_bg)
        wb_closed = await item_state(worker_b, transparent_bg)
        self.assertTrue(coord_only["active"])
        self.assertFalse(coord_only["open"])
        self.assertNotEqual(coord_only["bg"], "rgba(0, 0, 0, 0)")
        self.assertEqual((wa_closed["active"], wa_closed["open"], wa_closed["bg"]), (False, False, "rgba(0, 0, 0, 0)"))
        self.assertEqual((wb_closed["active"], wb_closed["open"], wb_closed["bg"]), (False, False, "rgba(0, 0, 0, 0)"))

        # Open Worker A on desktop split view: Worker A is focused (.active.is-open-thread) and
        # Coordinator visibly stays selected (.is-open-thread) with card surface in Light & Dark themes.
        await self.click(f'#worker-list [data-thread-id="{worker_a}"]')
        await self.wait(
            "q('#coordinator-pane').checkVisibility() && q('#worker-pane').checkVisibility()"
            f" && q('#worker-list [data-thread-id=\"{worker_a}\"]').classList.contains('active')"
            f" && q('#coordinator-slot [data-thread-id=\"{coord}\"]').classList.contains('is-open-thread')"
        )
        for theme, expected_bg in (("light", "rgb(255, 255, 255)"), ("dark", "rgb(33, 33, 33)")):
            await set_theme(theme)
            await clear_hover()
            st_coord = await item_state(coord, expected_bg)
            st_wa = await item_state(worker_a, expected_bg)
            st_wb = await item_state(worker_b, transparent_bg)
            self.assertEqual((st_wa["active"], st_wa["open"]), (True, True), (theme, st_wa))
            self.assertEqual(st_wa["bg"], expected_bg, (theme, st_wa))
            self.assertEqual(st_wa["weight"], "580", (theme, st_wa))
            self.assertNotEqual(st_wa["shadow"], "none", (theme, st_wa))

            self.assertEqual((st_coord["active"], st_coord["open"]), (False, True), (theme, st_coord))
            self.assertEqual(st_coord["bg"], expected_bg, (theme, st_coord))
            self.assertNotEqual(st_coord["bg"], "rgba(0, 0, 0, 0)", (theme, st_coord))
            self.assertNotEqual(st_coord["border"], "rgba(0, 0, 0, 0)", (theme, st_coord))
            self.assertNotEqual(st_coord["border"], st_wa["border"], (theme, st_coord, st_wa))
            self.assertNotEqual(st_coord["shadow"], "none", (theme, st_coord))
            self.assertEqual(st_coord["weight"], "560", (theme, st_coord))

            self.assertEqual((st_wb["active"], st_wb["open"], st_wb["bg"]), (False, False, "rgba(0, 0, 0, 0)"), (theme, st_wb))
            self.assertEqual(st_wb["weight"], "500", (theme, st_wb))
            await save_shot(f"desktop_split_worker_focused_{theme}")

        # Focus back into Coordinator pane directly: Coordinator gets .active.is-open-thread while
        # Worker A keeps .is-open-thread with visible selected card background.
        await set_theme("light")
        await self.click("#coordinator-pane #composer-input")
        await self.wait(
            f"q('#coordinator-slot [data-thread-id=\"{coord}\"]').classList.contains('active')"
            f" && q('#coordinator-slot [data-thread-id=\"{coord}\"]').classList.contains('is-open-thread')"
            f" && !q('#worker-list [data-thread-id=\"{worker_a}\"]').classList.contains('active')"
            f" && q('#worker-list [data-thread-id=\"{worker_a}\"]').classList.contains('is-open-thread')"
        )
        await clear_hover()
        st_coord = await item_state(coord, light_bg)
        st_wa = await item_state(worker_a, light_bg)
        self.assertEqual(st_coord["bg"], "rgb(255, 255, 255)")
        self.assertEqual(st_coord["weight"], "580")
        self.assertEqual(st_wa["bg"], "rgb(255, 255, 255)")
        self.assertEqual(st_wa["weight"], "560")
        self.assertNotEqual(st_wa["border"], "rgba(0, 0, 0, 0)")
        self.assertNotEqual(st_wa["border"], st_coord["border"])
        await save_shot("desktop_split_coord_focused_light")

        # Maximize Worker pane via ⋯ menu: Coordinator is hidden and loses .is-open-thread; restoring brings it back.
        await self.click("#worker-btn-header-more")
        await self.visible("#btn-maximize-worker-pane")
        await self.click("#btn-maximize-worker-pane")
        await self.wait(
            "q('#app').classList.contains('is-worker-maximized')"
            " && !q('#coordinator-pane').checkVisibility()"
            f" && !q('#coordinator-slot [data-thread-id=\"{coord}\"]').classList.contains('is-open-thread')"
            f" && q('#worker-list [data-thread-id=\"{worker_a}\"]').classList.contains('active')"
            f" && getComputedStyle(q('#coordinator-slot [data-thread-id=\"{coord}\"]')).backgroundColor === 'rgba(0, 0, 0, 0)'"
        )
        await clear_hover()
        st_coord_max = await item_state(coord, transparent_bg)
        st_wa_max = await item_state(worker_a, light_bg)
        self.assertEqual((st_coord_max["active"], st_coord_max["open"], st_coord_max["bg"]), (False, False, "rgba(0, 0, 0, 0)"))
        self.assertEqual((st_wa_max["active"], st_wa_max["open"], st_wa_max["bg"]), (True, False, "rgb(255, 255, 255)"))

        await self.click("#worker-btn-header-more")
        await self.visible("#btn-maximize-worker-pane")
        await self.click("#btn-maximize-worker-pane")
        await self.wait(
            "!q('#app').classList.contains('is-worker-maximized')"
            " && q('#coordinator-pane').checkVisibility()"
            f" && q('#coordinator-slot [data-thread-id=\"{coord}\"]').classList.contains('is-open-thread')"
            f" && q('#worker-list [data-thread-id=\"{worker_a}\"]').classList.contains('active')"
            f" && q('#worker-list [data-thread-id=\"{worker_a}\"]').classList.contains('is-open-thread')"
            f" && getComputedStyle(q('#coordinator-slot [data-thread-id=\"{coord}\"]')).backgroundColor === 'rgb(255, 255, 255)'"
        )
        await clear_hover()
        st_coord_restored = await item_state(coord, light_bg)
        self.assertEqual((st_coord_restored["active"], st_coord_restored["open"], st_coord_restored["bg"]), (False, True, "rgb(255, 255, 255)"))

        # Closing Worker pane returns desktop to single-pane Coordinator selection.
        await self.click("#btn-close-worker-pane")
        await self.wait(
            "!q('#worker-pane').checkVisibility()"
            f" && q('#coordinator-slot [data-thread-id=\"{coord}\"]').classList.contains('active')"
            f" && !q('#coordinator-slot [data-thread-id=\"{coord}\"]').classList.contains('is-open-thread')"
            f" && !q('#worker-list [data-thread-id=\"{worker_a}\"]').classList.contains('is-open-thread')"
        )
        await clear_hover()
        st_wa_after_close = await item_state(worker_a, transparent_bg)
        self.assertEqual((st_wa_after_close["active"], st_wa_after_close["open"], st_wa_after_close["bg"]), (False, False, "rgba(0, 0, 0, 0)"))

        # Mobile 390x844 single-pane view: opening Worker A leaves Coordinator unselected (transparent, no classes),
        # and resizing back to desktop 1440x900 restores split selection on both panes immediately.
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.wait("window.innerWidth === 390 && q('#btn-toggle-sidebar').checkVisibility()")
        await self.open_phone_sidebar()
        await self.click(f'#worker-list [data-thread-id="{worker_a}"]', touch=True)
        await self.wait(
            "!q('#sidebar.open') && !q('#coordinator-pane').checkVisibility() && q('#worker-pane').checkVisibility()"
        )
        await self.open_phone_sidebar()
        await clear_hover()
        st_coord_mob = await item_state(coord, transparent_bg)
        st_wa_mob = await item_state(worker_a, light_bg)
        self.assertEqual((st_coord_mob["active"], st_coord_mob["open"], st_coord_mob["bg"]), (False, False, "rgba(0, 0, 0, 0)"))
        self.assertEqual((st_wa_mob["active"], st_wa_mob["open"], st_wa_mob["bg"]), (True, False, "rgb(255, 255, 255)"))

        await self.cdp.set_viewport(1440, 900, mobile=False)
        await self.wait(
            "q('#coordinator-pane').checkVisibility() && q('#worker-pane').checkVisibility()"
            f" && q('#coordinator-slot [data-thread-id=\"{coord}\"]').classList.contains('is-open-thread')"
            f" && q('#worker-list [data-thread-id=\"{worker_a}\"]').classList.contains('active')"
            f" && q('#worker-list [data-thread-id=\"{worker_a}\"]').classList.contains('is-open-thread')"
        )
        await clear_hover()
        st_coord_back = await item_state(coord, light_bg)
        self.assertEqual((st_coord_back["active"], st_coord_back["open"], st_coord_back["bg"]), (False, True, "rgb(255, 255, 255)"))

        # Resizing directly from desktop split back to narrow mobile clears .is-open-thread immediately.
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.wait(
            "window.innerWidth === 390 && !q('#coordinator-pane').checkVisibility() && q('#worker-pane').checkVisibility()"
            f" && !q('#coordinator-slot [data-thread-id=\"{coord}\"]').classList.contains('is-open-thread')"
            f" && q('#worker-list [data-thread-id=\"{worker_a}\"]').classList.contains('active')"
            f" && !q('#worker-list [data-thread-id=\"{worker_a}\"]').classList.contains('is-open-thread')"
        )
        await self.open_phone_sidebar()
        await clear_hover()
        st_coord_mob2 = await item_state(coord, transparent_bg)
        self.assertEqual((st_coord_mob2["active"], st_coord_mob2["open"], st_coord_mob2["bg"]), (False, False, "rgba(0, 0, 0, 0)"))

    async def test_return_to_project_sidebar_selection_and_resolved_indicator(self):
        project_a = self.new_project("Return Select Alpha")
        project_b = self.new_project("Return Select Beta")
        pid_a, coord_a = project_a["project"]["id"], project_a["coordinator"]["id"]
        pid_b, coord_b = project_b["project"]["id"], project_b["coordinator"]["id"]
        self.api(f"/api/projects/{pid_a}", "PATCH", {"pinned": True, "theme_color": "rose"})
        self.api(f"/api/projects/{pid_b}", "PATCH", {"pinned": True, "theme_color": "pine"})

        worker_a1 = self.api(f"/api/projects/{pid_a}/threads", "POST", {
            "title": "Fix effort selection", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        worker_a2 = self.api(f"/api/projects/{pid_a}/threads", "POST", {
            "title": "Add Follow System theme", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        worker_a3 = self.api(f"/api/projects/{pid_a}/threads", "POST", {
            "title": "Install Pi coding agent CLI locally", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        worker_b1 = self.api(f"/api/projects/{pid_b}/threads", "POST", {
            "title": "Beta active worker", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]

        screenshot_dir = os.environ.get("TERRACE_RETURN_SIDEBAR_SHOT_DIR")
        if screenshot_dir:
            Path(screenshot_dir).mkdir(parents=True, exist_ok=True)

        async def save_shot(name: str) -> None:
            if not screenshot_dir:
                return
            await self.cdp.eval_js("document.fonts.ready.then(() => true)")
            await asyncio.sleep(0.18)
            shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (Path(screenshot_dir) / f"{name}.png").write_bytes(base64.b64decode(shot["data"]))

        async def set_theme(theme: str) -> None:
            current = await self.cdp.eval_js("document.documentElement.dataset.theme")
            if current != theme:
                await self.choose_theme(theme, via_js=True)
                await self.wait(f"document.documentElement.dataset.theme === {json.dumps(theme)}")
            await asyncio.sleep(0.16)

        async def clear_hover() -> None:
            await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": 1, "y": 1})
            await asyncio.sleep(0.14)

        async def sidebar_state() -> dict:
            return await self.cdp.eval_js("""(() => {
                const items = [...document.querySelectorAll('#sidebar .thread-item[data-thread-id]')].map(el => {
                    const cs = getComputedStyle(el);
                    return {
                        id: el.dataset.threadId,
                        parent: el.parentElement?.id || '',
                        active: el.classList.contains('active'),
                        open: el.classList.contains('is-open-thread'),
                        visible: el.checkVisibility(),
                        bg: cs.backgroundColor,
                        border: cs.borderTopColor,
                    };
                });
                const rs = document.getElementById('resolved-section');
                const sum = rs?.querySelector(':scope > summary');
                const sumCs = sum ? getComputedStyle(sum) : null;
                const ind = document.getElementById('resolved-open-indicator');
                const title = document.getElementById('resolved-open-title');
                return {
                    project: document.getElementById('project-switcher-name')?.textContent || '',
                    workerVisible: Boolean(document.getElementById('worker-pane')?.checkVisibility()),
                    workerTitle: document.getElementById('worker-active-thread-title')?.textContent || '',
                    resolvedOpen: Boolean(rs?.open),
                    summaryHasOpen: Boolean(sum?.classList.contains('has-open-thread')),
                    summaryActiveOpen: Boolean(sum?.classList.contains('is-active-open')),
                    summaryBg: sumCs?.backgroundColor || '',
                    summaryBorder: sumCs?.borderTopColor || '',
                    indicatorVisible: Boolean(ind?.checkVisibility()),
                    indicatorTitle: title?.textContent || '',
                    items,
                };
            })()""")

        def by_id(snap: dict, tid: str) -> dict:
            for item in snap["items"]:
                if item["id"] == tid:
                    return item
            raise AssertionError(f"thread {tid} missing from sidebar: {snap}")

        # 1) Open Project A on worker_a3 (while active), switch to Project B, resolve worker_a3 while away,
        #    and return to Project A. Stale resolved preference must be cleared and an active worker opened & selected.
        await self.open(1440, 900, mobile=False, thread=worker_a3)
        await self.wait(
            "q('#coordinator-pane').checkVisibility() && q('#worker-pane').checkVisibility() && "
            "q('#worker-active-thread-title').textContent === 'Install Pi coding agent CLI locally'"
        )
        await self.click(f'#pinned-projects-list [data-project-id="{pid_b}"] .pinned-project-select')
        await self.wait(
            "q('#project-switcher-name').textContent === 'Return Select Beta' && "
            f"q('#worker-list [data-thread-id=\"{worker_b1}\"]')?.classList.contains('is-open-thread')"
        )

        self.api(f"/api/threads/{worker_a3}/resolve", "POST")
        await asyncio.sleep(0.25)

        await self.click(f'#pinned-projects-list [data-project-id="{pid_a}"] .pinned-project-select')
        await self.wait(
            "q('#project-switcher-name').textContent === 'Return Select Alpha' && "
            f"Boolean(q('#coordinator-slot [data-thread-id=\"{coord_a}\"]')) && "
            "q('#worker-pane').checkVisibility() && "
            "q('#worker-active-thread-title').textContent !== 'Beta active worker' && "
            "q('#worker-active-thread-title').textContent !== 'Install Pi coding agent CLI locally'"
        )
        await clear_hover()
        snap1 = await sidebar_state()
        self.assertIn(snap1["workerTitle"], ("Fix effort selection", "Add Follow System theme"))
        self.assertFalse(snap1["resolvedOpen"])
        self.assertFalse(snap1["summaryHasOpen"])
        self.assertFalse(snap1["indicatorVisible"])
        shown_active_id = worker_a1 if snap1["workerTitle"] == "Fix effort selection" else worker_a2
        st_coord1 = by_id(snap1, coord_a)
        st_worker1 = by_id(snap1, shown_active_id)
        self.assertEqual((st_coord1["active"], st_coord1["open"], st_coord1["visible"]), (True, True, True))
        self.assertEqual((st_worker1["active"], st_worker1["open"], st_worker1["visible"]), (False, True, True))
        self.assertNotEqual(st_worker1["bg"], "rgba(0, 0, 0, 0)")
        stored_worker_pref = await self.cdp.eval_js(
            f"localStorage.getItem('terrace_last_worker_tid_{pid_a}')"
        )
        self.assertEqual(stored_worker_pref, shown_active_id)

        # 2) Select active worker_a2, switch to Beta, then return to Alpha with ?summary=1 gated so we verify
        #    BOTH immediate cached render AND post-revalidation state keep Coordinator + worker_a2 visibly selected.
        await self.click(f'#worker-list [data-thread-id="{worker_a2}"]')
        await self.wait(f"q('#worker-list [data-thread-id=\"{worker_a2}\"]').classList.contains('active')")
        await self.click(f'#pinned-projects-list [data-project-id="{pid_b}"] .pinned-project-select')
        await self.wait("q('#project-switcher-name').textContent === 'Return Select Beta'")

        await self.dirty_summary(pid_a)
        await self.cdp.eval_js(f"""(() => {{
            const origFetch = window.fetch.bind(window);
            window.__origFetch = origFetch;
            window.__gatedSummary = [];
            window.__releaseSummary = () => {{
                window.__gatedSummary.splice(0).forEach(fn => fn());
                window.fetch = origFetch;
            }};
            window.fetch = (url, opts) => {{
                if (String(url).includes('/api/projects/{pid_a}?summary=1')) {{
                    return new Promise((resolve, reject) => {{
                        window.__gatedSummary.push(() => origFetch(url, opts).then(resolve, reject));
                    }});
                }}
                return origFetch(url, opts);
            }};
        }})()""")
        await self.click(f'#pinned-projects-list [data-project-id="{pid_a}"] .pinned-project-select')
        await self.wait(
            "window.__gatedSummary.length === 1 && q('#project-switcher-name').textContent === 'Return Select Alpha' && "
            f"q('#coordinator-slot [data-thread-id=\"{coord_a}\"]').classList.contains('active') && "
            f"q('#coordinator-slot [data-thread-id=\"{coord_a}\"]').classList.contains('is-open-thread') && "
            f"q('#worker-list [data-thread-id=\"{worker_a2}\"]').classList.contains('is-open-thread')"
        )
        await self.cdp.eval_js("window.__releaseSummary()")
        await asyncio.sleep(0.25)

        for theme, expected_bg in (("light", "rgb(255, 255, 255)"), ("dark", "rgb(33, 33, 33)")):
            await set_theme(theme)
            await clear_hover()
            snap2 = await sidebar_state()
            st_c = by_id(snap2, coord_a)
            st_w = by_id(snap2, worker_a2)
            self.assertEqual((st_c["active"], st_c["open"], st_c["bg"]), (True, True, expected_bg), (theme, st_c))
            self.assertEqual((st_w["active"], st_w["open"], st_w["bg"]), (False, True, expected_bg), (theme, st_w))
            self.assertFalse(snap2["summaryHasOpen"])
            await save_shot(f"return_active_split_{theme}")

        # 2b) Uncached return via Project Switcher after reloading on Beta with stale resolved preference for Alpha.
        await self.click(f'#pinned-projects-list [data-project-id="{pid_b}"] .pinned-project-select')
        await self.wait("q('#project-switcher-name').textContent === 'Return Select Beta'")
        prev_beta_boot_saved_at = await self.cdp.eval_js(
            f"(() => {{ localStorage.setItem('terrace_last_worker_tid_{pid_a}', {json.dumps(worker_a3)}); "
            "window.__beforeReload = true; "
            "return JSON.parse(localStorage.getItem('terrace_boot_snapshot_v1') || '{}').savedAt || 0; })()"
        )
        await self.cdp.reload()
        await self.wait(
            "!window.__beforeReload && q('#project-switcher-name')?.textContent === 'Return Select Beta' && "
            f"q('#conn-dot.ok') && (JSON.parse(localStorage.getItem('terrace_boot_snapshot_v1') || '{{}}').savedAt || 0) > {int(prev_beta_boot_saved_at)} && "
            "(JSON.parse(localStorage.getItem('terrace_boot_snapshot_v1') || '{}').savedAt || 0) >= Math.floor(performance.timeOrigin)"
        )
        await self.click("#btn-project-switcher")
        await self.click(f'.project-switcher-row[data-project-id="{pid_a}"] .project-switcher-option')
        await self.wait(
            "q('#project-switcher-name').textContent === 'Return Select Alpha' && "
            f"Boolean(q('#coordinator-slot [data-thread-id=\"{coord_a}\"]')) && "
            "q('#worker-pane').checkVisibility() && "
            "q('#worker-active-thread-title').textContent !== 'Beta active worker' && "
            "q('#worker-active-thread-title').textContent !== 'Install Pi coding agent CLI locally'"
        )
        snap2b = await sidebar_state()
        self.assertFalse(snap2b["summaryHasOpen"])
        self.assertTrue(by_id(snap2b, coord_a)["active"])
        self.assertTrue(by_id(snap2b, coord_a)["open"])
        opened_uncached_id = worker_a1 if snap2b["workerTitle"] == "Fix effort selection" else worker_a2
        self.assertTrue(by_id(snap2b, opened_uncached_id)["open"])
        self.assertTrue(by_id(snap2b, opened_uncached_id)["visible"])

        # 2c) Browser Back/Forward between Beta and Alpha keeps both split panes visibly selected.
        await self.cdp.eval_js("history.back()")
        await self.wait(
            "q('#project-switcher-name').textContent === 'Return Select Beta' && "
            f"q('#coordinator-slot [data-thread-id=\"{coord_b}\"]')?.classList.contains('is-open-thread') && "
            f"q('#worker-list [data-thread-id=\"{worker_b1}\"]')?.classList.contains('is-open-thread')"
        )
        await self.cdp.eval_js("history.forward()")
        await self.wait(
            "q('#project-switcher-name').textContent === 'Return Select Alpha' && "
            f"q('#coordinator-slot [data-thread-id=\"{coord_a}\"]')?.classList.contains('is-open-thread') && "
            f"q('#worker-list [data-thread-id=\"{opened_uncached_id}\"]')?.classList.contains('is-open-thread')"
        )

        # 2d) Full page reload at '/' with stale resolved last_tid_<pid_a> skips the resolved worker and opens active split.
        prev_alpha_boot_saved_at = await self.cdp.eval_js(
            f"(() => {{ localStorage.setItem('terrace_last_tid_{pid_a}', {json.dumps(worker_a3)}); "
            f"localStorage.setItem('terrace_last_worker_tid_{pid_a}', {json.dumps(worker_a3)}); "
            "window.__beforeReload = true; "
            "return JSON.parse(localStorage.getItem('terrace_boot_snapshot_v1') || '{}').savedAt || 0; })()"
        )
        self.cdp._page_loaded.clear()
        await self.cdp.send("Page.navigate", {"url": self.browser_base + "/"})
        await asyncio.wait_for(self.cdp._page_loaded.wait(), timeout=10)
        await self.wait(
            "!window.__beforeReload && q('#project-switcher-name')?.textContent === 'Return Select Alpha' && "
            "q('#conn-dot.ok') && q('#worker-pane')?.checkVisibility() && "
            "q('#worker-active-thread-title')?.textContent !== 'Install Pi coding agent CLI locally' && "
            f"(JSON.parse(localStorage.getItem('terrace_boot_snapshot_v1') || '{{}}').savedAt || 0) > {int(prev_alpha_boot_saved_at)} && "
            "(JSON.parse(localStorage.getItem('terrace_boot_snapshot_v1') || '{}').savedAt || 0) >= Math.floor(performance.timeOrigin)"
        )
        snap2d = await sidebar_state()
        self.assertFalse(snap2d["summaryHasOpen"])
        self.assertTrue(by_id(snap2d, coord_a)["open"])
        reloaded_active_id = worker_a1 if snap2d["workerTitle"] == "Fix effort selection" else worker_a2
        self.assertTrue(by_id(snap2d, reloaded_active_id)["open"])
        self.assertTrue(by_id(snap2d, reloaded_active_id)["visible"])

        # 3) Explicitly opening resolved worker_a3 while #resolved-section is collapsed highlights summary
        #    (.has-open-thread + compact indicator) and marks the resolved row when expanded.
        # Recent threads load separately after reload. Wait for them to appear
        # below Resolved before CDP measures the summary's click coordinates.
        await self.wait(
            "q('#recents-section')?.checkVisibility() && "
            f"q('#recents-list [data-thread-id=\"{worker_b1}\"]')"
        )
        await self.click("#resolved-section > summary")
        await self.wait(f"q('#resolved-section[open]') && q('#resolved-list [data-thread-id=\"{worker_a3}\"]')?.checkVisibility()")
        await self.click(f'#resolved-list [data-thread-id="{worker_a3}"]')
        await self.wait(
            "q('#worker-active-thread-title').textContent === 'Install Pi coding agent CLI locally' && "
            f"q('#resolved-list [data-thread-id=\"{worker_a3}\"]').classList.contains('active') && "
            f"q('#resolved-list [data-thread-id=\"{worker_a3}\"]').classList.contains('is-open-thread')"
        )
        # Collapse #resolved-section while worker_a3 stays open -> summary lights up with card highlight + title indicator.
        await self.click("#resolved-section > summary")
        await self.wait("!q('#resolved-section').open && q('#resolved-section > summary').classList.contains('has-open-thread')")
        for theme, expected_bg in (("light", "rgb(255, 255, 255)"), ("dark", "rgb(33, 33, 33)")):
            await set_theme(theme)
            await clear_hover()
            snap3 = await sidebar_state()
            self.assertFalse(snap3["resolvedOpen"])
            self.assertTrue(snap3["summaryHasOpen"], (theme, snap3))
            self.assertTrue(snap3["summaryActiveOpen"], (theme, snap3))
            self.assertEqual(snap3["summaryBg"], expected_bg, (theme, snap3))
            self.assertTrue(snap3["indicatorVisible"], (theme, snap3))
            self.assertEqual(snap3["indicatorTitle"], "Install Pi coding agent CLI locally")
            self.assertEqual((by_id(snap3, coord_a)["active"], by_id(snap3, coord_a)["open"]), (False, True))
            await save_shot(f"resolved_collapsed_open_indicator_{theme}")

        # Focus Coordinator while resolved worker_a3 remains open in right pane -> summary keeps .has-open-thread
        # (drops .is-active-open), Coordinator gets .active.is-open-thread.
        await self.click("#coordinator-pane #composer-input")
        await self.wait(
            f"q('#coordinator-slot [data-thread-id=\"{coord_a}\"]').classList.contains('active') && "
            "q('#resolved-section > summary').classList.contains('has-open-thread') && "
            "!q('#resolved-section > summary').classList.contains('is-active-open')"
        )

        # Expanding #resolved-section hides the summary pill and highlights the resolved item inside #resolved-list.
        await self.click("#resolved-section > summary")
        await self.wait(
            "q('#resolved-section[open]') && !q('#resolved-open-indicator').checkVisibility() && "
            f"q('#resolved-list [data-thread-id=\"{worker_a3}\"]').classList.contains('is-open-thread')"
        )
        # Collapse again and switch to active worker_a1 -> summary clears .has-open-thread completely.
        await self.click("#resolved-section > summary")
        await self.click(f'#worker-list [data-thread-id="{worker_a1}"]')
        await self.wait(
            f"q('#worker-list [data-thread-id=\"{worker_a1}\"]').classList.contains('active') && "
            "!q('#resolved-section > summary').classList.contains('has-open-thread')"
        )

        # 4) Narrow mobile view (< 1024px): returning to Project A selects Coordinator; opening resolved worker_a3
        #    while #resolved-section is collapsed lights up #resolved-section > summary.
        await self.cdp.send("Page.navigate", {"url": "about:blank"})
        await self.wait("location.href === 'about:blank'")
        await self.open(390, 844, mobile=True, thread=worker_a3)
        await self.wait(
            "!q('#coordinator-pane').checkVisibility() && q('#worker-pane').checkVisibility() && "
            "q('#active-thread-title')?.textContent === 'Install Pi coding agent CLI locally' && "
            "(JSON.parse(localStorage.getItem('terrace_boot_snapshot_v1') || '{}').savedAt || 0) >= Math.floor(performance.timeOrigin)"
        )
        await self.open_phone_sidebar()
        snap_mob_res = await sidebar_state()
        self.assertFalse(snap_mob_res["resolvedOpen"])
        self.assertTrue(snap_mob_res["summaryHasOpen"])
        self.assertTrue(snap_mob_res["summaryActiveOpen"])
        self.assertTrue(snap_mob_res["indicatorVisible"])
        self.assertEqual(snap_mob_res["indicatorTitle"], "Install Pi coding agent CLI locally")
        await self.click(f'#pinned-projects-list [data-project-id="{pid_b}"] .pinned-project-select', touch=True)
        await self.wait(f"location.hash === '#thread/{coord_b}' && !q('#app').dataset.projectLoad && "
                        "getComputedStyle(q('#sidebar')).visibility === 'hidden'")
        await self.open_phone_sidebar()
        await self.click(f'#pinned-projects-list [data-project-id="{pid_a}"] .pinned-project-select', touch=True)
        await self.wait(
            f"location.hash === '#thread/{coord_a}' && !q('#app').dataset.projectLoad && "
            f"q('#coordinator-slot [data-thread-id=\"{coord_a}\"]')?.classList.contains('active') && "
            "q('#coordinator-pane').checkVisibility() && !q('#worker-pane').checkVisibility() && "
            "getComputedStyle(q('#sidebar')).visibility === 'hidden'"
        )
        await self.open_phone_sidebar()
        snap_mob_back = await sidebar_state()
        self.assertEqual((by_id(snap_mob_back, coord_a)["active"], by_id(snap_mob_back, coord_a)["open"]), (True, False))
        self.assertFalse(snap_mob_back["summaryHasOpen"])

    async def test_mobile_report_ask_banner_jumps_to_the_decision_line(self):
        (self.root / "report-ask-mode").touch()
        project = self.new_project("Report ask")
        pid, coord = project["project"]["id"], project["coordinator"]["id"]
        shot_dir = Path(os.environ["TERRACE_CAPTURE_REPORT_ASK_DIR"]) if os.environ.get("TERRACE_CAPTURE_REPORT_ASK_DIR") else None

        async def save_shot(name):
            if shot_dir:
                shot_dir.mkdir(parents=True, exist_ok=True)
                raw = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
                (shot_dir / f"{name}.png").write_bytes(base64.b64decode(raw["data"]))

        async def waiting_worker(title):
            # Queue, so a Coordinator turn about the first worker cannot absorb the second spawn as a steer.
            self.api(f"/api/threads/{coord}/messages", "POST", {"content": f"Spawn report ask worker: {title}", "mode": "queue"})
            deadline = time.monotonic() + 30
            while time.monotonic() < deadline:
                for t in self.api(f"/api/projects/{pid}/threads")["threads"]:
                    if (t["role"] == "worker" and t["title"] == title and t["status"] == "done" and
                            not t.get("is_running") and (t.get("pending_request") or {}).get("status") == "pending"):
                        self.restore_legacy_request(t)
                        return t
                await asyncio.sleep(0.1)
            self.fail(f"worker {title!r} never waited for the user")

        async def switch_in_app(thread_id):
            # A hash change selects the thread inside the running page; the marker shows no reload happened.
            await self.cdp.eval_js(f"window.__reportAskPage = true; location.hash = '#thread/{thread_id}'")
            await self.wait(f"window.__reportAskPage === true && q('#attention-banner').checkVisibility() && "
                            f"location.hash === '#thread/{thread_id}'")

        highlight = "CSS.highlights.get('terrace-ask')"
        ask = "预发布服务器的日志要按天还是按周汇总？（仅统计预览流量）"
        restart = await waiting_worker("Summarize staging logs")
        export = await waiting_worker("Choose the export format")
        table = await waiting_worker("Review the staging table")
        await self.open(390, 844, mobile=True, thread=restart["id"])
        await self.cdp.eval_js("document.querySelector('#btn-lang').click()")
        await self.wait("q('#attention-banner').checkVisibility() && q('#attention-jump').textContent === '跳到问题'")
        await self.wait("q('#messages-container').textContent.includes('第 29 段')")
        await save_shot("banner")
        box = "document.querySelector('#messages-container')"
        await self.wait(f"{box}.scrollHeight - {box}.clientHeight - {box}.scrollTop < 4")
        await self.click("#attention-jump", touch=True)
        await asyncio.sleep(0.4)
        await save_shot("jumped")

        # The server stated the request as the header's decision, so the card, the thread
        # summary and the Coordinator's view all read the same sentence.
        # The request shows the recorded summary while the turn runs; when it ends, the server
        # states it as the header's decision, so the card, the thread summary and the
        # Coordinator's view read the same sentence.
        deadline = time.monotonic() + 10
        while (stated := self.api(f"/api/threads/{restart['id']}")["thread"])["last_summary"] != ask and time.monotonic() < deadline:
            await asyncio.sleep(0.1)
        self.assertEqual((stated["pending_request"]["question"], stated["last_summary"]), (ask, ask))
        await self.wait(f"q('#attention-question').textContent === {json.dumps(ask)}")
        metrics = await self.cdp.eval_js("""(() => {
          const q = document.querySelector('#attention-question');
          const root = document.documentElement, banner = document.querySelector('#attention-banner');
          return [q.scrollHeight - q.clientHeight, root.scrollWidth - root.clientWidth,
                  banner.scrollWidth - banner.clientWidth,
                  document.querySelector('#attention-more').checkVisibility(), getComputedStyle(q).fontSize];
        })()""")
        self.assertLessEqual(metrics[0], 1, "the ask must be fully readable without expanding")
        self.assertEqual(metrics[1:], [0, 0, False, "14px"])

        # Only the header's last line is marked: not the label mentioned on the first
        # header line, the quote, the table row or the code block in the body.
        line = await self.cdp.wait_for(f"""(() => {{
          const highlight = {highlight};
          const range = highlight && [...highlight][0];
          if (!range) return false;
          const rect = range.getBoundingClientRect(), view = {box}.getBoundingClientRect();
          const banner = document.querySelector('#attention-banner').getBoundingClientRect();
          const centered = Math.abs((rect.top + rect.bottom) / 2 - (view.top + view.bottom) / 2) < 40;
          return rect.height > 0 && rect.top >= view.top && rect.bottom <= view.bottom && rect.top >= banner.bottom &&
            [range.toString(), highlight.size, centered, range.startContainer.nodeName,
             !!range.commonAncestorContainer.closest?.('code, pre, blockquote, table')];
        }})()""")
        self.assertEqual(line, [f"需用户决定 | {ask}", 1, True, "P", False])
        await self.wait("q('#attention-kind').textContent === '问题'")
        await self.choose_theme("dark", via_js=True)
        await asyncio.sleep(1.4)
        await save_shot("jumped-dark")
        await self.choose_theme("light", via_js=True)

        # The language button re-renders the transcript and drops the mark.
        await self.cdp.eval_js("document.querySelector('#btn-lang').click()")
        await self.wait(f"{highlight} === undefined && q('#attention-jump').textContent === 'Jump to question'")
        await self.cdp.eval_js("document.querySelector('#btn-lang').click()")
        await self.wait("q('#attention-jump').textContent === '跳到问题'")

        # Switching threads inside the page drops the mark too.
        await self.click("#attention-jump", touch=True)
        await self.wait(f"{highlight}?.size === 1")
        await switch_in_app(export["id"])
        await self.wait("q('#attention-question').textContent.startsWith('Should the export use JSON or Markdown?')")
        await self.wait(f"{highlight} === undefined")

        # A long recorded question with no report header stays clamped, expands in
        # place, and Jump to question lands on the message without marking a line.
        await self.wait("q('#attention-more').checkVisibility() && q('#attention-more').textContent === '展开'")
        clamped = await self.cdp.eval_js("(() => { const q = document.querySelector('#attention-question'); return q.scrollHeight > q.clientHeight + 1; })()")
        self.assertTrue(clamped)
        await self.click("#attention-more", touch=True)
        await self.wait("q('#attention-question').classList.contains('expanded') && q('#attention-more').textContent === '收起' && "
                        "q('#attention-more').getAttribute('aria-expanded') === 'true'")
        await self.wait("(() => { const q = document.querySelector('#attention-question'); "
                        "return getComputedStyle(q).display === 'block' && q.getBoundingClientRect().height > 80; })()")
        await save_shot("expanded")
        await self.click("#attention-more", touch=True)
        await self.wait("!q('#attention-question').classList.contains('expanded') && q('#attention-more').textContent === '展开'")
        await self.click("#attention-jump", touch=True)
        await asyncio.sleep(0.4)
        self.assertTrue(await self.cdp.eval_js(f"{highlight} === undefined"))

        # Answering the request removes its mark.
        await switch_in_app(restart["id"])
        await self.wait(f"q('#attention-question').textContent === {json.dumps(ask)}")
        await self.click("#attention-jump", touch=True)
        await self.wait(f"{highlight}?.size === 1")
        await self.click("#attention-dismiss", touch=True)
        await self.wait(f"!q('#attention-banner').checkVisibility() && {highlight} === undefined")

        # A reply that opens with a table has no header of its own: the request keeps the
        # worker's question, and the header-like lines in its second paragraph are not marked.
        await switch_in_app(table["id"])
        await self.wait("q('#messages-container').textContent.includes('Wrong body line?') && q('#attention-question').textContent === 'May I archive the staging table?'")
        await self.wait("q('.msg-bubble > .md-block .md-table-wrap table')")
        stated = self.api(f"/api/threads/{table['id']}")["thread"]
        self.assertEqual((stated["pending_request"]["question"], stated["last_summary"]), ("May I archive the staging table?",) * 2)
        await self.click("#attention-jump", touch=True)
        await asyncio.sleep(0.4)
        await save_shot("table-jumped")
        self.assertTrue(await self.cdp.eval_js(f"{highlight} === undefined"))

    async def test_cardless_authorization_banner_actions_queue_and_dismiss(self):
        (self.root / "cardless-approval-ux-mode").touch()
        fake_claude = self.root / "missing-claude"
        fake_claude.write_text(
            "#!/bin/sh\n"
            "# aliases:{opus:{default:\"claude-opus-4-6\",per_provider:{}},"
            "sonnet:{default:\"claude-sonnet-4-6\",per_provider:{}},"
            "haiku:{default:\"claude-haiku-4-5\",per_provider:{}}}\n"
            "exit 0\n"
        )
        fake_claude.chmod(0o700)
        shot_dir = Path(os.environ["TERRACE_CAPTURE_APPROVAL_UX_DIR"]) if os.environ.get("TERRACE_CAPTURE_APPROVAL_UX_DIR") else None
        if shot_dir:
            shot_dir.mkdir(parents=True, exist_ok=True)

        async def save_shot(name: str) -> None:
            if not shot_dir:
                return
            raw = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (shot_dir / f"{name}.png").write_bytes(base64.b64decode(raw["data"]))

        workspace = self.scan / "cardless-approval-ux"
        workspace.mkdir()
        created = self.api("/api/projects", "POST", {
            "name": "Cardless Approval UX",
            "workspace_path": str(workspace),
            "coordinator_driver": "agy",
            "coordinator_model": "",
            "worker_driver": "agy",
            "worker_model": "",
        })
        pid = created["project"]["id"]
        coord = created["coordinator"]["id"]

        async def waiting_worker(title, timeout=10.0):
            worker_id = await self.cdp.wait_for(f"""fetch('/api/projects/{pid}/threads').then(r => r.json()).then(
              a => a.threads.find(t => t.role === 'worker' && t.title === {json.dumps(title)})?.id)""", timeout=timeout)
            worker = await self.cdp.wait_for(f"""fetch('/api/threads/{worker_id}').then(r => r.json()).then(
              a => a.thread.pending_request && !a.thread.is_running && a.thread)""", timeout=timeout)
            self.restore_legacy_request(worker)
            await self.cdp.reload()
            await self.wait("q('#attention-workers .thread-item')")
            return self.api(f"/api/threads/{worker_id}")["thread"]

        async def wait_for_coordinator_report(worker_id, marker):
            # A running Coordinator can steer the next Send into its current report turn.
            # Wait for its completed reply to this worker's specific report, including batched updates.
            await self.cdp.wait_for(f"""fetch('/api/threads/{coord}').then(r => r.json()).then(a => {{
              const report = a.messages.at(-2), reply = a.messages.at(-1);
              return a.thread.status === 'idle' && report?.role === 'worker_report' &&
                report.content.includes('{worker_id}') && report.content.includes({json.dumps(marker)}) &&
                reply?.role === 'assistant' && reply.status === 'done';
            }})""")

        await self.open(1440, 900, mobile=False, thread=coord)

        # 1. Spawn a worker that opens a cardless kind="authorization" request, then queue 2 Coordinator follow-ups.
        await self.fill("#composer-input", "Spawn cardless auth worker")
        await self.click("#btn-send")
        auth_worker = await waiting_worker("Run host verification")
        auth_wid = auth_worker["id"]
        self.assertEqual(auth_worker["pending_request"]["kind"], "authorization")
        self.assertIsNone(auth_worker["pending_request"].get("approval"))

        # Wait for Coordinator notification turn to settle before queueing Coordinator follow-ups.
        await wait_for_coordinator_report(auth_wid, "**blocked**")
        await self.fill("#composer-input", f"Queue followups for {auth_wid}")
        await self.click("#btn-send")
        await self.cdp.wait_for(f"""fetch('/api/threads/{auth_wid}/queue').then(r => r.json()).then(a => a.queue.length === 2)""")

        # Also patch worker runtime to claude:opus so the screenshot proves both fixes together!
        self.api(f"/api/threads/{auth_wid}", "PATCH", {"driver": "claude", "model": "opus"})

        # Open the auth worker in desktop split view (1440x900).
        await self.click(f'#attention-workers [data-thread-id="{auth_wid}"] .attention-thread-link')
        await self.wait(
            f"location.hash === '#thread/{auth_wid}' && "
            "q('#worker-attention-banner').checkVisibility() && "
            "!q('#worker-attention-approve') && !q('#worker-attention-deny') && "
            "q('#worker-attention-reply').checkVisibility() && "
            "q('#worker-attention-dismiss').checkVisibility() && "
            "q('#worker-attention-jump').checkVisibility() && "
            "q('#worker-btn-runtime-picker .runtime-picker-model')?.textContent.trim() === 'Opus 4.6'"
        )
        # Verify queue tray shows blocked hint and zero Steer buttons while waiting_user.
        await self.wait(
            "q('#worker-composer-queue .queue-blocked-hint')?.checkVisibility() && "
            "document.querySelectorAll('#worker-composer-queue [data-queue-steer]').length === 0 && "
            "document.querySelectorAll('#worker-composer-queue .queue-item').length === 2"
        )
        # Verify zero horizontal overflow on desktop split pane.
        desktop_metrics = await self.cdp.eval_js("""(() => {
          const banner = document.querySelector('#worker-attention-banner');
          const actions = document.querySelector('#worker-attention-actions');
          const pane = document.querySelector('#worker-pane');
          return {
            docOverflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
            paneOverflow: pane.scrollWidth - pane.clientWidth,
            bannerOverflow: banner.scrollWidth - banner.clientWidth,
            actionsOverflow: actions.scrollWidth - actions.clientWidth,
            dismissText: document.querySelector('#worker-attention-dismiss').textContent.trim(),
            kind: document.querySelector('#worker-attention-kind').textContent.trim(),
            replyText: document.querySelector('#worker-attention-reply').textContent.trim(),
          };
        })()""")
        self.assertEqual(desktop_metrics["docOverflow"], 0, desktop_metrics)
        self.assertLessEqual(desktop_metrics["paneOverflow"], 1, desktop_metrics)
        self.assertLessEqual(desktop_metrics["bannerOverflow"], 1, desktop_metrics)
        self.assertLessEqual(desktop_metrics["actionsOverflow"], 1, desktop_metrics)
        self.assertEqual(
            (desktop_metrics["kind"], desktop_metrics["replyText"], desktop_metrics["dismissText"]),
            ("Authorization required", "Reply", "Dismiss"),
        )
        await save_shot("desktop-1440-cardless-approval-en")

        # Clicking Reply focuses the worker composer cleanly.
        await self.click("#worker-attention-reply")
        await self.wait("document.activeElement === q('#worker-composer-input')")

        # Check mobile 390x844 layout & ZH translations + screenshot.
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.wait(
            "q('#attention-banner').checkVisibility() && "
            "!q('#attention-approve') && !q('#attention-deny') && "
            "q('#attention-reply').checkVisibility() && "
            "q('#attention-dismiss').checkVisibility() && "
            "q('#composer-queue .queue-blocked-hint')?.checkVisibility() && "
            "document.querySelectorAll('#composer-queue [data-queue-steer]').length === 0 && "
            "q('#btn-runtime-picker .runtime-picker-model')?.textContent.trim() === 'Opus 4.6'"
        )
        mobile_overflow = await self.cdp.eval_js("""(() => ({
          docOverflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
          bannerOverflow: document.querySelector('#attention-banner').scrollWidth - document.querySelector('#attention-banner').clientWidth,
          actionsOverflow: document.querySelector('#attention-actions').scrollWidth - document.querySelector('#attention-actions').clientWidth,
        }))()""")
        self.assertEqual(mobile_overflow["docOverflow"], 0, mobile_overflow)
        self.assertLessEqual(mobile_overflow["bannerOverflow"], 1, mobile_overflow)
        self.assertLessEqual(mobile_overflow["actionsOverflow"], 1, mobile_overflow)
        await save_shot("mobile-390-cardless-approval-en")

        # Switch to ZH and capture mobile screenshot too.
        await self.open_phone_sidebar()
        await self.toggle_language(touch=True)
        await self.wait(
            "q('#attention-kind').textContent.trim() === '等待授权' && "
            "q('#attention-reply').textContent.trim() === '回复' && "
            "q('#attention-dismiss').textContent.trim() === '忽略' && "
            "q('#composer-queue .queue-blocked-hint').textContent.trim() === '等待处理上方请求'"
        )
        await self.click("#btn-close-sidebar", touch=True)
        await self.wait("!q('#sidebar').classList.contains('open') && q('#sidebar').getBoundingClientRect().right <= 0.5")
        await save_shot("mobile-390-cardless-approval-zh")

        # Return to the desktop layout and restore the fixture driver.
        await self.open_phone_sidebar()
        await self.toggle_language(touch=True)
        await self.wait("q('#attention-kind').textContent.trim() === 'Authorization required'")
        await self.click("#btn-close-sidebar", touch=True)
        await self.wait("!q('#sidebar').classList.contains('open') && q('#sidebar').getBoundingClientRect().right <= 0.5")
        self.api(f"/api/threads/{auth_wid}", "PATCH", {"driver": "agy", "model": ""})
        await self.cdp.set_viewport(1440, 900, mobile=False)
        await self.visible("#worker-attention-reply")
        await self.wait("q('#worker-btn-runtime-picker').dataset.driver === 'agy'")

        await self.fill("#worker-composer-input", "Keep the check paused.")
        await self.click("#worker-btn-send")
        await self.wait("!q('#worker-attention-banner').checkVisibility()")
        def reply_queue_drained():
            snapshot = self.api(f"/api/threads/{auth_wid}")
            messages = snapshot["messages"]
            return (not snapshot["thread"].get("pending_request") and not snapshot["thread"].get("is_running")
                    and not snapshot["queue"]
                    and any(m["role"] == "user" and m["content"] == "Keep the check paused." for m in messages)
                    and any("Completed queued follow-up 2." in m["content"] for m in messages))

        await self.wait_for_path(self.server, reply_queue_drained)

        # 2. Spawn a second cardless authorization worker + queue 2 Coordinator follow-ups, then test Dismiss!
        await wait_for_coordinator_report(auth_wid, "Completed queued follow-up 2.")
        await self.fill("#composer-input", "Spawn cardless dismiss worker")
        await self.wait("!q('#btn-send').disabled")
        await self.click("#btn-send")
        dismiss_wid = (await waiting_worker("Cleanup staging cache", timeout=20.0))["id"]
        await wait_for_coordinator_report(dismiss_wid, "**blocked**")
        await self.fill("#composer-input", f"Queue followups for {dismiss_wid}")
        await self.click("#btn-send")
        await self.cdp.wait_for(f"""fetch('/api/threads/{dismiss_wid}/queue').then(r => r.json()).then(a => a.queue.length === 2)""")

        await self.click(f'#attention-workers [data-thread-id="{dismiss_wid}"] .attention-thread-link')
        await self.wait(
            f"location.hash === '#thread/{dismiss_wid}' && "
            "q('#worker-attention-dismiss').checkVisibility() && "
            "document.querySelectorAll('#worker-composer-queue .queue-item').length === 2"
        )
        # Clicking Dismiss clears the banner immediately and drains both queued Coordinator follow-ups!
        await self.click("#worker-attention-dismiss")
        await self.wait("!q('#worker-attention-banner').checkVisibility()")
        await self.cdp.wait_for(f"""fetch('/api/threads/{dismiss_wid}').then(r => r.json()).then(
          a => !a.thread.pending_request && !a.thread.is_running && a.queue.length === 0 &&
               a.messages.some(m => m.content.includes('Completed queued follow-up 2.')))""")

        # 3. Verify non-authorization cardless request (kind="clarification") shows Reply + Dismiss, hides Approve/Deny.
        await wait_for_coordinator_report(dismiss_wid, "Completed queued follow-up 2.")
        await self.fill("#composer-input", "Spawn cardless clarification worker")
        await self.click("#btn-send")
        clarify_wid = (await waiting_worker("Confirm output format"))["id"]
        await self.click(f'#attention-workers [data-thread-id="{clarify_wid}"] .attention-thread-link')
        await self.wait(
            f"location.hash === '#thread/{clarify_wid}' && "
            "q('#worker-attention-banner').checkVisibility() && "
            "q('#worker-attention-kind').textContent.trim() === 'Question' && "
            "!q('#worker-attention-approve') && "
            "!q('#worker-attention-deny') && "
            "q('#worker-attention-reply').checkVisibility() && "
            "q('#worker-attention-dismiss').checkVisibility()"
        )
        # Missing/deleted source_message_id on Jump to question falls back gracefully to toast + composer focus.
        clarify_req = self.api(f"/api/threads/{clarify_wid}")["thread"]["pending_request"]
        with closing(sqlite3.connect(self.data / "projects.db")) as conn:
            conn.execute("DELETE FROM messages WHERE id = ?", (clarify_req["source_message_id"],))
            conn.commit()
        self.expected_errors[404, f"/api/threads/{clarify_wid}/messages/{clarify_req['source_message_id']}"] += 1
        await self.cdp.reload()
        await self.wait(f"location.hash === '#thread/{clarify_wid}' && q('#worker-attention-jump').checkVisibility()")
        await self.click("#worker-attention-jump")
        await self.wait(
            "document.activeElement === q('#worker-composer-input') && "
            "q('#toast-container').textContent.includes('Original question message is no longer available')"
        )
        # SWR boot cache may issue a /read for the directly deleted source_message_id before live fetch completes.
        swr_read_404 = (404, f"/api/threads/{clarify_wid}/read")
        for status, url in self.cdp.http_errors:
            if (status, urlsplit(url).path) == swr_read_404:
                self.expected_errors[swr_read_404] += 1

    async def test_worker_access_and_effort_badges(self):
        project = self.new_project("Review")
        pid = project["project"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Inspect the fixtures", "workspace_mode": "shared", "auto_start": False,
            "access_mode": "read_only", "driver": "agy", "effort": "high",
        })["thread"]
        wid = worker["id"]
        await self.open(1440, 900, thread=wid)
        for parent in (f'.thread-item[data-thread-id="{wid}"]', "#worker-pane .chat-header"):
            await self.visible(parent + " .worker-read-only")
            await self.visible(parent + " .worker-effort")
            self.assertEqual(await self.cdp.eval_js(
                f"""document.querySelector('{parent} .worker-effort').textContent"""
            ), "high")
        self.assertFalse(await self.cdp.eval_js(
            "Boolean(document.querySelector('#coordinator-pane .chat-header .worker-badges'))"
        ))

    async def test_option_a_header_alignment_and_vertical_space_desktop_and_mobile(self):
        workspace = self.scan / "option-a-space"
        workspace.mkdir()
        self.git(workspace, "init", "-q", "-b", "main")
        (workspace / "app.txt").write_text("line 1\nline 2\n")
        self.git(workspace, "add", "app.txt")
        self.git(workspace, "-c", "user.name=Terrace", "-c", "user.email=test@example.com", "commit", "-qm", "Initial")
        project = self.api("/api/projects", "POST", {
            "name": "Terrace Layout",
            "workspace_path": str(workspace),
        })
        pid = project["project"]["id"]
        cid = project["coordinator"]["id"]
        long_title = "Design thread-view header & vertical-space redesign across desktop and mobile"
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": long_title,
            "workspace_mode": "worktree",
            "auto_start": False,
        })["thread"]
        wid = worker["id"]
        wt = Path(worker["workdir"])
        (wt / "app.txt").write_text("line 1\nline 2 updated\nline 3 added\n")
        self.git(wt, "add", "app.txt")
        self.git(wt, "-c", "user.name=Terrace", "-c", "user.email=test@example.com", "commit", "-qm", "Worker commit")
        (wt / "notes.txt").write_text("uncommitted working tree line\n")

        # 1. Desktop Split-Pane (1440x900): flush 44px headers, zero duplicate top branch bar, single-line empty composer.
        await self.open(1440, 900, thread=wid)
        await self.visible("#coordinator-pane")
        await self.visible("#worker-pane")
        await self.visible("#worker-git-bar")
        await self.wait("q('#worker-git-bar-ahead-behind')?.textContent.includes('↑1 ↓0')")
        desktop_metrics = await self.cdp.eval_js("""(() => {
            const rect = s => document.querySelector(s)?.getBoundingClientRect();
            const ch = rect('#coordinator-pane .chat-header');
            const wh = rect('#worker-pane .chat-header');
            const wm = rect('#worker-messages-container');
            const wc = rect('#worker-composer-box');
            const wi = rect('#worker-composer-input');
            const gb = rect('#worker-git-bar');
            const coordBtns = [...document.querySelectorAll('#coordinator-pane .chat-header button')].filter(b => b.checkVisibility());
            const workerBtns = [...document.querySelectorAll('#worker-pane .chat-header button')].filter(b => b.checkVisibility());
            return {
                coordHeaderH: Math.round(ch.height),
                workerHeaderH: Math.round(wh.height),
                flushDelta: Math.abs(ch.bottom - wh.bottom),
                hasTopBranchBar: Boolean(document.querySelector('#header-branch-review, #worker-branch-review')),
                coordBtnCount: coordBtns.length,
                workerBtnCount: workerBtns.length,
                gitBarH: Math.round(gb.height),
                gitBarOverflow: document.querySelector('#worker-git-bar').scrollWidth - document.querySelector('#worker-git-bar').clientWidth,
                workerInputH: Math.round(wi.height),
                workerComposerBoxH: Math.round(wc.height),
                workerPlaceholder: document.querySelector('#worker-composer-input').getAttribute('data-placeholder'),
                workerNetContentH: Math.round(wm.height),
            };
        })()""")
        self.assertEqual(desktop_metrics["coordHeaderH"], 44, desktop_metrics)
        self.assertEqual(desktop_metrics["workerHeaderH"], 44, desktop_metrics)
        self.assertLessEqual(desktop_metrics["flushDelta"], 0.5, desktop_metrics)
        self.assertFalse(desktop_metrics["hasTopBranchBar"], desktop_metrics)
        # The split coordinator header keeps the Notes toggle and the ⋯ menu.
        self.assertEqual(desktop_metrics["coordBtnCount"], 2, desktop_metrics)
        self.assertEqual(desktop_metrics["workerBtnCount"], 4, desktop_metrics)
        self.assertEqual(desktop_metrics["gitBarH"], 30, desktop_metrics)
        self.assertLessEqual(desktop_metrics["gitBarOverflow"], 0, desktop_metrics)
        self.assertGreaterEqual(desktop_metrics["workerInputH"], 36, desktop_metrics)
        self.assertLessEqual(desktop_metrics["workerInputH"], 44, desktop_metrics)
        self.assertLessEqual(desktop_metrics["workerComposerBoxH"], 96, desktop_metrics)
        self.assertEqual(desktop_metrics["workerPlaceholder"], "Message worker…")
        self.assertGreaterEqual(desktop_metrics["workerNetContentH"], 705, desktop_metrics)
        await self.assert_swipe_layout(1440, 900)

        # Dismissing unified Git bar expands reading room; ⋯ -> Show Git status bar brings it back cleanly.
        await self.click("#worker-git-bar-dismiss")
        await self.wait("!q('#worker-git-bar').checkVisibility()")
        dismissed_h = await self.cdp.eval_js("Math.round(document.querySelector('#worker-messages-container').getBoundingClientRect().height)")
        self.assertGreaterEqual(dismissed_h, desktop_metrics["workerNetContentH"] + 30)
        await self.click("#worker-btn-header-more")
        await self.visible("#btn-worker-show-git-bar")
        await self.click("#btn-worker-show-git-bar")
        await self.visible("#worker-git-bar")

        # Refresh button inside unified Git bar stays functional.
        await self.click("#worker-git-bar-refresh")
        await self.visible("#worker-git-bar")

        # 2. Mobile Worker (390x844): 46px single-row header, 36px back chevron, >= +100px net content gain (baseline 494px -> >=660px).
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.wait("window.innerWidth === 390 && q('#btn-return-coordinator').checkVisibility() && q('#worker-git-bar').checkVisibility()")
        mobile_worker = await self.cdp.eval_js("""(() => {
            const rect = s => document.querySelector(s)?.getBoundingClientRect();
            const wh = rect('#worker-pane .chat-header');
            const ret = rect('#btn-return-coordinator');
            const title = rect('#active-thread-title');
            const more = rect('#btn-header-more');
            const wm = rect('#messages-container');
            const wc = rect('#composer-box');
            const wi = rect('#composer-input');
            const gb = rect('#worker-git-bar');
            const btns = [...document.querySelectorAll('#worker-pane .chat-header button')].filter(b => b.checkVisibility());
            return {
                headerH: Math.round(wh.height),
                returnW: Math.round(ret.width),
                returnH: Math.round(ret.height),
                moreW: Math.round(more.width),
                moreH: Math.round(more.height),
                titleW: Math.round(title.width),
                btnCount: btns.length,
                hasTopBranchBar: Boolean(document.querySelector('#header-branch-review, #worker-branch-review')),
                gitBarH: Math.round(gb.height),
                gitBarOverflow: document.querySelector('#worker-git-bar').scrollWidth - document.querySelector('#worker-git-bar').clientWidth,
                inputH: Math.round(wi.height),
                composerBoxH: Math.round(wc.height),
                netContentH: Math.round(wm.height),
            };
        })()""")
        self.assertLessEqual(mobile_worker["headerH"], 52, mobile_worker)
        self.assertEqual(mobile_worker["headerH"], 46, mobile_worker)
        self.assertGreaterEqual(mobile_worker["returnW"], 36, mobile_worker)
        self.assertGreaterEqual(mobile_worker["returnH"], 36, mobile_worker)
        self.assertGreaterEqual(mobile_worker["moreW"], 36, mobile_worker)
        self.assertGreaterEqual(mobile_worker["moreH"], 36, mobile_worker)
        self.assertGreaterEqual(mobile_worker["titleW"], 180, mobile_worker)
        # The Notes toggle adds one: the phone worker view keeps a way to the notes.
        self.assertEqual(mobile_worker["btnCount"], 4, mobile_worker)
        self.assertFalse(mobile_worker["hasTopBranchBar"], mobile_worker)
        self.assertEqual(mobile_worker["gitBarH"], 30, mobile_worker)
        self.assertLessEqual(mobile_worker["gitBarOverflow"], 0, mobile_worker)
        self.assertGreaterEqual(mobile_worker["inputH"], 32, mobile_worker)
        self.assertLessEqual(mobile_worker["inputH"], 40, mobile_worker)
        self.assertLessEqual(mobile_worker["composerBoxH"], 94, mobile_worker)
        # Baseline mobile worker net content was 494px; Option A delivers >=660px (>= +166px net gain, well above >= +100px).
        self.assertGreaterEqual(mobile_worker["netContentH"], 660, mobile_worker)
        await self.assert_swipe_layout(390, 844)

        # 3. Mobile Coordinator (390x844): 46px single-row header with inline Coord pill & compact composer.
        await self.click("#btn-return-coordinator", touch=True)
        await self.wait(f"location.hash === '#thread/{cid}' && q('#coordinator-pane').checkVisibility()")
        mobile_coord = await self.cdp.eval_js("""(() => {
            const rect = s => document.querySelector(s)?.getBoundingClientRect();
            const ch = rect('#coordinator-pane .chat-header');
            const cm = rect('#messages-container');
            const cc = rect('#composer-box');
            const ci = rect('#composer-input');
            const badge = document.querySelector('#active-role-badge');
            return {
                headerH: Math.round(ch.height),
                badgeText: badge.textContent,
                badgeVisible: badge.checkVisibility(),
                inputH: Math.round(ci.height),
                composerBoxH: Math.round(cc.height),
                netContentH: Math.round(cm.height),
            };
        })()""")
        self.assertEqual(mobile_coord["headerH"], 46, mobile_coord)
        self.assertEqual(mobile_coord["badgeText"], "Coord", mobile_coord)
        self.assertTrue(mobile_coord["badgeVisible"], mobile_coord)
        self.assertGreaterEqual(mobile_coord["inputH"], 32, mobile_coord)
        self.assertLessEqual(mobile_coord["inputH"], 40, mobile_coord)
        self.assertLessEqual(mobile_coord["composerBoxH"], 94, mobile_coord)
        self.assertGreaterEqual(mobile_coord["netContentH"], 690, mobile_coord)
        await self.assert_swipe_layout(390, 844)

    @go_chrome_harness.with_sso
    async def test_channel_owner_stale_approval(self):
        (self.root / "publish-approval-mode").touch()
        project = self.new_project("Channel release")
        pid, tid = project["project"]["id"], project["coordinator"]["id"]
        self.api(f"/api/projects/{pid}/channel-bindings", "POST", {
            "adapter_id": "mock", "conversation_id": "review", "conversation_kind": "group",
            "thread_id": tid, "owner_ids": ["reviewer"], "running_mode": "queue",
        })
        await self.open(thread=tid)
        self.api(f"/api/threads/{tid}/messages", "POST", {"content": "Request a synthetic publish"})
        card = "#attention-approval .approval-card"
        await self.visible(card)
        request_id = self.api(f"/api/threads/{tid}")["thread"]["pending_request"]["id"]
        status, body = self.channel_request("POST", "/channel/v1/events", {
            "event_id": "owner-note", "message_ids": ["note"], "reply_to_id": "note",
            "conversation": {"id": "review", "kind": "group"},
            "sender": {"id": "reviewer", "name": "Reviewer"}, "text": "Review the draft first.",
        })
        self.assertEqual(status, 200, body)
        self.assertEqual(json.loads(body)["status"], "accepted")
        self.expected_errors[409, f"/api/threads/{tid}/approvals/{request_id}/decision"] += 1
        await self.click(f"{card} button[data-decision=approved]")
        await self.visible(f"{card} .approval-stale")
        await self.visible(f"{card} [data-acknowledge-stale]")
        self.assertEqual(self.api(f"/api/threads/{tid}")["thread"]["pending_request"]["status"], "pending")
        await self.click(f"{card} button[data-decision=denied]")
        await self.wait("q('#messages-container .approval-card[data-state=denied]')")
        await self.wait("q('#messages-container').textContent.includes('Review noted.')")

    async def test_tasks_overview_accent_isolation(self):
        projects = {}
        plan = json.dumps({"steps": [
            {"id": "one", "title": "Read samples", "status": "done"},
            {"id": "two", "title": "Compare results", "status": "in_progress"},
        ]})
        for name, color in [
            ("Harbor", "mint"), ("Beacon", "crimson"), ("Archive", ""), ("Valley", "blue"),
            ("Ember", "#ff6600"), ("Grove", "pine"), ("Quarry", "stone"), ("Reef", "coral"),
            ("Cloud", "sky"), ("Garden", "orchid"),
        ]:
            project = self.new_project(name)
            pid, tid = project["project"]["id"], project["coordinator"]["id"]
            self.api(f"/api/projects/{pid}", "PATCH", {"theme_color": color, "pinned": True})
            projects[color] = (pid, tid)

        review_pid = projects["orchid"][0]
        review = self.api(f"/api/projects/{review_pid}/threads", "POST", {
            "title": "Check sample report", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        done = self.api(f"/api/projects/{projects['pine'][0]}/threads", "POST", {
            "title": "Collect samples", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.execute("UPDATE threads SET status='done' WHERE id=?", (done,))
            db.execute("UPDATE threads SET status='waiting_user' WHERE id=?", (review,))
            db.execute("""INSERT INTO thread_requests
                          (id, project_id, thread_id, kind, owner, question, created_at, updated_at)
                          VALUES('req_report', ?, ?, 'review', 'user', 'Review the sample report?',
                                 '2026-12-16T08:30:00Z', '2026-12-16T08:30:00Z')""", (review_pid, review))
            for index, (_, tid) in enumerate(projects.values()):
                stamp = f"2026-12-16T08:{30 - index}:00Z"
                db.execute("UPDATE threads SET status='running', plan_json=?, updated_at=? WHERE id=?",
                           (plan, stamp, tid))
                db.execute("INSERT INTO messages(id, thread_id, role, content, status, created_at) "
                           "VALUES(?, ?, 'assistant', '', 'streaming', ?)", (f"msg_sample_{index}", tid, stamp))

        await self.open(1440, 960, thread=projects["mint"][1])
        for theme in ("light", "dark"):
            await self.choose_theme(theme, via_js=True)
            previous = None
            for active in ("mint", "crimson", "blue", "#ff6600"):
                pid, tid = projects[active]
                if await self.cdp.eval_js("document.documentElement.dataset.projectAccent") != active:
                    await self.click(f'#pinned-projects-list [data-project-id="{pid}"] .pinned-project-select')
                await self.wait(
                    f"document.documentElement.dataset.projectAccent === '{active}' && "
                    f"document.documentElement.dataset.theme === '{theme}' && location.hash === '#thread/{tid}' && "
                    "q('#coordinator-slot .running .work-orb-dot') && q('.work-status-orb .work-stars path')"
                )
                await self.click("#btn-sidebar-tasks")
                await self.visible("#modal-tasks")
                await self.wait(f"document.querySelectorAll('.tasks-plan-track > span').length === {len(projects)}")
                await self.press("Tab", 9)
                sample = await self.cdp.eval_js("""(() => {
                    const style = (selector, parent = document) => getComputedStyle(parent.querySelector(selector));
                    const probe = document.body.appendChild(document.createElement('span'));
                    const token = name => {
                        probe.style.color = 'var(' + name + ')';
                        return getComputedStyle(probe).color;
                    };
                    const secondary = token('--text-secondary'), accent = token('--accent');
                    probe.remove();
                    const fills = selectors => selectors.map(s => style(s + ' .work-orb-dot').fill);
                    const aggregate = fills(['#btn-sidebar-tasks .sidebar-tasks-running-dot',
                        '.tasks-summary-running .sidebar-tasks-running-dot', '.tasks-section-dot.is-running']);
                    const single = [style('#coordinator-slot .running .work-orb-dot').fill,
                        style('.work-status-orb .work-stars path').fill];
                    // Pinned running counts provide an independent, theme-aware reference.
                    const palette = {};
                    for (const pill of document.querySelectorAll('#pinned-projects-list .project-running-count')) {
                        palette[pill.dataset.projectColor] = getComputedStyle(pill).color;
                    }
                    const focus = card => {
                        card.focus({preventScroll: true});
                        card.getAnimations().forEach(animation => animation.finish());
                        return getComputedStyle(card).borderTopColor;
                    };
                    const cards = {};
                    for (const card of document.querySelectorAll('#modal-tasks .tasks-item-running')) {
                        cards[card.dataset.projectId] = {
                            colors: [style('.tasks-running-dot .work-orb-dot', card).fill,
                                style('.tasks-plan-track > span', card).backgroundColor,
                                style('.tasks-role-pill.is-coordinator', card).color,
                                focus(card)],
                            ring: getComputedStyle(card).boxShadow,
                            tint: style('.tasks-role-pill.is-coordinator', card).backgroundColor,
                        };
                    }
                    const review = style('.tasks-kind-pill[data-kind="review"]');
                    const other = [review.color, focus(document.querySelector('.tasks-item-attention')),
                        focus(document.querySelector('.tasks-item-recent'))];
                    return {secondary, accent, aggregate, single, palette, cards, other};
                })()""")
                context = (theme, active)
                self.assertEqual(sample["aggregate"], [sample["secondary"]] * 3, context)
                self.assertEqual(sample["single"], [sample["accent"]] * 2, context)
                self.assertEqual(sample["accent"], sample["palette"][active], context)
                self.assertEqual(sample["other"], [sample["palette"][c] for c in ("orchid", "orchid", "pine")], context)
                for color, (project_id, _) in projects.items():
                    expected = sample["palette"][color or "stone"]
                    self.assertEqual(sample["cards"][project_id]["colors"], [expected] * 4, (*context, color))
                current = (sample["aggregate"], sample["cards"])
                if previous:
                    self.assertEqual(current, previous, context)
                previous = current
                await self.click("#modal-tasks .modal-close")
                await self.wait("q('#modal-tasks').classList.contains('hidden')")

    @go_chrome_harness.with_sso
    async def test_global_tasks_overview_desktop_and_mobile(self):
        (self.root / "publish-approval-mode").touch()
        harbor = self.new_project("Harbor")
        lantern = self.new_project("Lantern")
        harbor_pid, harbor_cid = harbor["project"]["id"], harbor["coordinator"]["id"]
        lantern_pid, lantern_cid = lantern["project"]["id"], lantern["coordinator"]["id"]
        self.api(f"/api/projects/{harbor_pid}", "PATCH", {"theme_color": "blue"})
        self.api(f"/api/projects/{lantern_pid}", "PATCH", {"theme_color": "amber"})

        # Trigger a real pending approval on Lantern Coordinator via publish-approval-mode.
        self.api(f"/api/threads/{lantern_cid}/messages", "POST", {"content": "Request a synthetic publish"})
        deadline = time.monotonic() + 25
        while time.monotonic() < deadline:
            t = self.api(f"/api/threads/{lantern_cid}")["thread"]
            req = t.get("pending_request") or {}
            if req.get("owner") == "user" and req.get("kind") == "authorization" and req.get("approval"):
                break
            await asyncio.sleep(0.1)
        else:
            self.fail("Timed out waiting for Lantern pending approval")

        # Create cross-project clarification, running plan worker, and recent done/error workers.
        ask_worker = self.api(f"/api/projects/{harbor_pid}/threads", "POST", {
            "title": "Clarify API pagination", "workspace_mode": "shared", "auto_start": False,
        })["thread"]
        running_worker = self.api(f"/api/projects/{lantern_pid}/threads", "POST", {
            "title": "Audit index coverage", "workspace_mode": "shared", "auto_start": False,
        })["thread"]
        done_worker = self.api(f"/api/projects/{harbor_pid}/threads", "POST", {
            "title": "Ship latency metrics", "workspace_mode": "shared", "auto_start": False,
        })["thread"]
        err_worker = self.api(f"/api/projects/{harbor_pid}/threads", "POST", {
            "title": "Verify webhook schema", "workspace_mode": "shared", "auto_start": False,
        })["thread"]

        ask_req_id = "req_tasks_clarify_1"
        plan_json = json.dumps({
            "steps": [
                {"id": "s1", "title": "Collect slow queries", "status": "done"},
                {"id": "s2", "title": "Inspect query plans", "status": "in_progress"},
                {"id": "s3", "title": "Summarize findings", "status": "pending"},
            ],
            "updated_at": "2026-12-16T08:05:00Z",
        })
        with closing(sqlite3.connect(self.data / "projects.db")) as database, database:
            database.execute(
                """INSERT INTO thread_requests
                   (id, project_id, thread_id, kind, owner, question, source_message_id, status,
                    resolution_summary, notify_coordinator, created_at, updated_at, action)
                   VALUES (?, ?, ?, 'clarification', 'user', ?, '', 'pending', '', 1,
                           '2026-12-16T08:00:00Z', '2026-12-16T08:00:00Z', '')""",
                (ask_req_id, harbor_pid, ask_worker["id"], "Should list endpoints return cursor tokens?"),
            )
            database.execute(
                "UPDATE threads SET status='waiting_user', last_summary=?, updated_at='2026-12-16T08:00:00Z' WHERE id=?",
                ("Should list endpoints return cursor tokens?", ask_worker["id"]),
            )
            database.execute(
                "UPDATE threads SET status='running', plan_json=?, updated_at='2026-12-16T08:06:00Z' WHERE id=?",
                (plan_json, running_worker["id"]),
            )
            database.execute(
                "UPDATE threads SET status='done', last_summary=?, updated_at='2026-12-16T08:04:00Z' WHERE id=?",
                ("Exported p95 latency summary.", done_worker["id"]),
            )
            database.execute(
                "UPDATE threads SET status='error', last_summary=?, updated_at='2026-12-16T08:03:00Z' WHERE id=?",
                ("Schema check exited with code 1.", err_worker["id"]),
            )

        # Verify GET /api/overview/tasks returns accurate cross-project payload.
        overview = self.api("/api/overview/tasks")
        self.assertEqual(overview["counts"], {"needs_you": 2, "running": 1, "recent_done": 2})
        self.assertEqual(overview["needs_you"][0]["project_id"], lantern_pid)
        self.assertEqual(overview["needs_you"][0]["kind"], "authorization")
        self.assertEqual(overview["needs_you"][0]["approval"]["target"], "release-notes@example.invalid")
        self.assertEqual(overview["needs_you"][1]["project_id"], harbor_pid)
        self.assertEqual(overview["needs_you"][1]["thread_id"], ask_worker["id"])
        self.assertEqual(overview["running"][0]["thread_id"], running_worker["id"])
        self.assertEqual(
            overview["running"][0]["plan_progress"],
            {"done": 1, "total": 3, "current_step": "Inspect query plans"},
        )
        self.assertEqual([item["thread_id"] for item in overview["recent_done"]], [done_worker["id"], err_worker["id"]])

        # Open Desktop on Harbor Coordinator and check sidebar counts.
        await self.open(1440, 900, thread=harbor_cid)
        await self.visible("#btn-sidebar-tasks")
        await self.wait(
            "q('#sidebar-tasks-badges .sidebar-tasks-attention')?.textContent === '2' && "
            "q('#sidebar-tasks-badges .sidebar-tasks-running')?.textContent.trim() === '1'"
        )

        # Keyboard shortcut guard: ignored in editable composer, opens otherwise, Esc closes.
        await self.cdp.eval_js("""(() => {
            const input = document.getElementById('composer-input');
            input.focus();
            input.dispatchEvent(new KeyboardEvent('keydown', { key: 'K', ctrlKey: true, shiftKey: true, bubbles: true, cancelable: true }));
        })()""")
        self.assertTrue(await self.cdp.eval_js("document.getElementById('modal-tasks').classList.contains('hidden')"))
        await self.cdp.eval_js("""(() => {
            document.activeElement?.blur?.();
            document.dispatchEvent(new KeyboardEvent('keydown', { key: 'K', ctrlKey: true, shiftKey: true, bubbles: true, cancelable: true }));
        })()""")
        await self.visible("#modal-tasks")
        await self.wait(
            "q('#tasks-needs-you-count')?.textContent === '2' && "
            "q('#tasks-running-count')?.textContent === '1' && "
            "q('#tasks-recent-count')?.textContent === '2'"
        )
        await self.cdp.eval_js(
            "document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }))"
        )
        await self.wait("document.getElementById('modal-tasks').classList.contains('hidden')")

        # Open Tasks overview via sidebar button and inspect sections + layout.
        await self.click("#btn-sidebar-tasks")
        await self.visible("#modal-tasks")
        await self.wait(
            "q('#tasks-needs-you-list').textContent.includes('release-notes@example.invalid') && "
            "q('#tasks-needs-you-list').textContent.includes('Should list endpoints return cursor tokens?') && "
            "q('#tasks-running-list').textContent.includes('Inspect query plans') && "
            "q('#tasks-recent-list').textContent.includes('Exported p95 latency summary.')"
        )
        for selector in (".sidebar-tasks-running-dot", ".tasks-summary-running", ".tasks-section-dot.is-running", ".tasks-running-dot"):
            await self.wait(f"q('{selector} .work-orb-dot-b')?.checkVisibility()")
        self.assertTrue(await self.cdp.eval_js("""(() => {
            const accent = selector => getComputedStyle(document.querySelector(selector)).getPropertyValue('--accent');
            return accent('.tasks-approval .approval-card') === accent('.tasks-item-running') &&
                accent('.tasks-approval .approval-card') !== accent(':root');
        })()"""))
        self.assertTrue(await self.cdp.eval_js("""(() => {
            const body = document.getElementById('tasks-modal-body');
            return document.documentElement.scrollWidth <= window.innerWidth &&
                body.scrollWidth <= body.clientWidth + 1;
        })()"""))

        shot_dir = os.environ.get("TERRACE_CAPTURE_TASKS_SCREENSHOTS")
        if shot_dir:
            dest = Path(shot_dir)
            dest.mkdir(parents=True, exist_ok=True)
            for theme in ("light", "dark"):
                await self.choose_theme(theme, via_js=True)
                await asyncio.sleep(0.15)
                shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
                (dest / f"tasks-desktop-{theme}.png").write_bytes(base64.b64decode(shot["data"]))

        # Verify mobile (390x844) layout keeps zero horizontal overflow in light & dark themes.
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.wait("window.innerWidth === 390")
        for theme in ("light", "dark"):
            await self.choose_theme(theme, via_js=True)
            await asyncio.sleep(0.1)
            self.assertTrue(await self.cdp.eval_js("""(() => {
                const body = document.getElementById('tasks-modal-body');
                return document.documentElement.scrollWidth <= window.innerWidth &&
                    body.scrollWidth <= body.clientWidth + 1;
            })()"""))
            if shot_dir:
                dest = Path(shot_dir)
                shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
                (dest / f"tasks-mobile-{theme}.png").write_bytes(base64.b64decode(shot["data"]))
        await self.choose_theme("light", via_js=True)
        await self.cdp.set_viewport(1440, 900, mobile=False)
        await self.wait("window.innerWidth === 1440")

        # A newer direct instruction must stop the first approval in Tasks.
        queued = self.api(f"/api/threads/{lantern_cid}/messages", "POST", {"content": "Review the draft first."})
        self.assertEqual(queued["action"], "queued")
        await self.wait("q('#tasks-needs-you-list .tasks-approval[role=listitem] > button:not([role])')")
        request_id = overview["needs_you"][0]["request_id"]
        self.expected_errors[409, f"/api/threads/{lantern_cid}/approvals/{request_id}/decision"] += 1
        await self.click("#tasks-needs-you-list .approval-card button[data-decision=approved]")
        await self.visible("#tasks-needs-you-list .approval-stale")
        await self.visible("#tasks-needs-you-list [data-acknowledge-stale]")
        self.assertFalse(self.api(f"/api/threads/{lantern_cid}")["thread"]["pending_request"]["approval"].get("decision"))

        # Clicking the cross-project Lantern approval switches projects & lands on the approval banner.
        await self.click(f'#tasks-needs-you-list .tasks-item[data-thread-id="{lantern_cid}"]')
        await self.wait(
            f"document.getElementById('modal-tasks').classList.contains('hidden') && "
            f"location.hash === '#thread/{lantern_cid}' && "
            f"q('#attention-banner').checkVisibility() && "
            f"q('#attention-approval .approval-card')?.checkVisibility()"
        )

        # The same warning follows the card. Only explicit confirmation resolves it.
        await self.visible("#attention-approval .approval-stale")
        await self.visible("#messages-container .approval-stale")
        await self.click("#attention-approval [data-acknowledge-stale]")
        await self.wait("q('#messages-container').textContent.includes('Published after the approval.')")
        await self.wait("q('#sidebar-tasks-badges .sidebar-tasks-attention')?.textContent === '1'")

        # Re-open Tasks view: only Harbor's clarification remains under Needs You.
        await self.click("#btn-sidebar-tasks")
        await self.visible("#modal-tasks")
        await self.wait(
            "q('#tasks-needs-you-count')?.textContent === '1' && "
            "!q('#tasks-needs-you-list').textContent.includes('release-notes@example.invalid') && "
            "q('#tasks-needs-you-list').textContent.includes('Should list endpoints return cursor tokens?')"
        )

        # Dismiss the remaining clarification while Tasks modal is open -> live WS refresh clears Needs You.
        self.api(f"/api/threads/{ask_worker['id']}/requests/{ask_req_id}/dismiss", "POST", {})
        await self.wait(
            "q('#tasks-section-needs-you').classList.contains('hidden') && "
            "!q('#sidebar-tasks-badges .sidebar-tasks-attention')"
        )

