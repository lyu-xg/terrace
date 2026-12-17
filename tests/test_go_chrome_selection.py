"""Message selection actions against the live Terrace server and synthetic CLI."""

import base64
import json
import os
from pathlib import Path

from tests import go_chrome_harness


class GoChromeSelectionTest(go_chrome_harness.GoChromeTest):
    block = '[data-msg-id="msg_answer"] .md-block[data-block-idx="2"]'
    phrase = "stale-while-revalidate"

    async def open_chat(self, mobile=False):
        tid = self.new_project("Field notes")["coordinator"]["id"]
        self.seed_unread_transcript(tid, [
            ("msg_prompt", "user", "How should we keep the trail map fast on a slow connection?", []),
            ("msg_answer", "assistant", "\n\n".join([
                "## Loading a trail map",
                "Keep the last map on the device so hikers can start reading it as soon as they open the app.",
                "Use stale-while-revalidate for the trail map. Show the saved version immediately, "
                "then check for a newer one in the background.",
                "### What needs a fresh check?",
                "Trail closures can change quickly. Show the last update time and refresh the closure "
                "list before a hiker starts a route.",
                "If the connection drops, keep the map visible and label the closure list as offline.",
            ]), []),
        ])
        self.api(f"/api/threads/{tid}/read", "POST", {"message_id": "msg_answer"})
        await self.open(375 if mobile else 1440, 812 if mobile else 900, mobile=mobile, thread=tid)
        await self.visible(self.block)
        return tid

    async def select_phrase(self, drag=False):
        coords = await self.cdp.eval_js(f"""(() => {{
            const node = document.querySelector('{self.block} p').firstChild;
            const range = document.createRange();
            const start = node.data.indexOf('{self.phrase}');
            range.setStart(node, start);
            range.setEnd(node, start + {len(self.phrase)});
            if (!{json.dumps(drag)}) {{
                getSelection().removeAllRanges();
                getSelection().addRange(range);
            }}
            const r = range.getBoundingClientRect();
            return [r.left + 1, r.right - 1, r.top + r.height/2];
        }})()""")
        if drag:
            x, end, y = coords
            for kind, pos in [("mousePressed", x), ("mouseMoved", end), ("mouseReleased", end)]:
                await self.cdp.send("Input.dispatchMouseEvent", {
                    "type": kind, "button": "left", "buttons": 0 if kind == "mouseReleased" else 1,
                    "clickCount": 1, "x": pos, "y": y,
                })
        await self.visible(".selection-toolbar .selection-explain")
        self.assertEqual(await self.cdp.eval_js("getSelection().toString()"), self.phrase)

    async def capture(self, name):
        if directory := os.environ.get("TERRACE_CAPTURE_EXPLAIN_DIR"):
            await self.wait("!q('.toast')")
            await self.cdp.eval_js("""Promise.allSettled(document.getAnimations()
                .filter(a => a instanceof CSSTransition).map(a => a.finished)).then(() => true)""")
            shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (Path(directory) / name).write_bytes(base64.b64decode(shot["data"]))

    async def test_hover_gutter_marker_and_toolbar_clear_the_text(self):
        tid = self.new_project("Field notes")["coordinator"]["id"]
        self.seed_unread_transcript(tid, [
            ("msg_prompt", "user", "How do I use the map offline?", []),
            ("msg_answer", "assistant", "\n\n".join([
                "出发前请在网络稳定的地方保存路线图，确认途中每一处岔路和补给站的位置。" * 4,
                "Keep a copy of the trail map on the device before leaving the visitor center. " * 3,
                "### Offline maps",
                "- Trail markers\n- Water stops",
                "```text\ntrail-map.json\n```",
                "> Download the map before leaving the visitor center.",
            ]), [{"name": "read_file", "status": "done", "output": "Map notes"}]),
        ])
        self.api(f"/api/threads/{tid}/read", "POST", {"message_id": "msg_answer"})
        await self.open(1440, 950, thread=tid)
        await self.visible("[data-msg-id=msg_answer] .activity-fold")
        for i, tag in enumerate(("p", "p", "h3", "ul", "pre", "blockquote")):
            selector = f'[data-msg-id=msg_answer] .md-block[data-block-idx="{i}"]'
            await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": 1, "y": 1})
            x, y = await self.point_inside(f"{selector} > {tag}")
            rect = f"document.querySelector('{selector} > {tag}').getBoundingClientRect().toJSON()"
            before = await self.cdp.eval_js(rect)
            await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": x, "y": y})
            await self.wait(f"getComputedStyle(q('{selector} > .block-hover-bar')).opacity === '1'")
            self.assertEqual(await self.cdp.eval_js(rect), before)
            geom = await self.cdp.eval_js(f"""(() => {{
                const block = document.querySelector('{selector}');
                const bar = block.querySelector('.block-hover-bar').getBoundingClientRect();
                const marker = getComputedStyle(block, '::before');
                const style = getComputedStyle(block);
                const pane = block.closest('.messages-container');
                const markerRight = block.getBoundingClientRect().left + parseFloat(marker.left) + parseFloat(marker.width);
                return {{x: bar.left + bar.width/2, bottom: bar.bottom, top: block.getBoundingClientRect().top,
                        overflow: pane.scrollWidth - pane.clientWidth,
                        blockStyle: [style.backgroundColor, style.outlineStyle, style.boxShadow, style.borderStyle],
                        visible: marker.content !== 'none' && Number(marker.opacity) > 0,
                        marker: [marker.left, marker.width, marker.top, marker.bottom].map(parseFloat),
                        gap: block.firstElementChild.getBoundingClientRect().left - markerRight}};
            }})()""")
            self.assertEqual(geom["blockStyle"], ["rgba(0, 0, 0, 0)", "none", "none", "none"], geom)
            self.assertTrue(geom["visible"], geom)
            self.assertEqual(geom["marker"], [-12, 3, 2, 2], geom)
            self.assertGreater(geom["gap"], 0, geom)
            self.assertEqual(geom["overflow"], 0, geom)
            self.assertGreaterEqual(geom["top"] - geom["bottom"], 3, geom)
            # Cross the transparent bridge into the toolbar without dropping hover.
            for pos in (geom["top"] + 2, (geom["top"] + geom["bottom"])/2, geom["bottom"] - 10):
                await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": geom["x"], "y": pos})
                await self.wait(f"q('{selector}').matches(':hover')")

    async def test_block_quick_reply_en(self):
        await self.check_block_quick_reply("en", "OK", "Quick reply: OK")

    async def test_block_quick_reply_zh(self):
        await self.check_block_quick_reply("zh", "可以", "快捷回复「可以」")

    async def check_block_quick_reply(self, lang, content, label):
        tid = await self.open_chat()
        if lang == "zh":
            await self.click("#btn-lang")
        button = self.block + " .block-quick-reply-btn"
        await self.wait(f"q('{button}')?.title === '{label}' && q('{button}').ariaLabel === '{label}'")
        await self.cdp.eval_js("getSelection().selectAllChildren(document.querySelector('[data-msg-id=msg_prompt] p'))")
        await self.visible(".selection-reply")
        await self.wait("!q('.role-user .block-quick-reply-btn') && !q('.selection-quick-reply')")
        await self.click(".selection-reply")
        draft = "What about offline navigation?"
        await self.fill("#composer-input", draft)
        original = "How should we keep the trail map fast on a slow connection?"
        await self.wait(f"q('#composer-reply-bar .composer-reply-excerpt').textContent === '{original}'")

        # Hold the POST so a second click cannot race a fast local response.
        self.set_reply("The plan is confirmed.")
        await self.cdp.eval_js("""(() => {
            const realFetch = window.fetch;
            window.quickPosts = 0;
            window.fetch = async (url, options) => {
                if (options?.method === 'POST' && url.endsWith('/messages') && ++window.quickPosts === 1) {
                    await new Promise(resolve => { window.releaseQuickReply = resolve; });
                }
                return realFetch(url, options);
            };
        })()""")
        x, y = await self.point_inside(self.block)
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": x, "y": y})
        await self.click(button)
        await self.wait(f"window.quickPosts === 1 && q('{button}').disabled")
        await self.cdp.eval_js(f"document.querySelector('{button}').click(); window.releaseQuickReply()")
        await self.wait("q('#messages-container').textContent.includes('The plan is confirmed.')")
        self.assertEqual(await self.cdp.eval_js("window.quickPosts"), 1)
        self.assertEqual(await self.composer_value(), draft)
        await self.wait(f"q('#composer-reply-bar .composer-reply-excerpt').textContent === '{original}' && "
                        f"!q('{button}').disabled")
        sent = self.api(f"/api/threads/{tid}/messages")["messages"]
        self.assertEqual([m["content"] for m in sent if m["role"] == "user"], [original, content])
        quote = sent[-2]["reply_to"]
        self.assertEqual(quote["message_id"], "msg_answer")
        self.assertEqual(quote["block_index"], 2)
        self.assertEqual(quote["excerpt"], "Use stale-while-revalidate for the trail map. Show the saved version "
                         "immediately, then check for a newer one in the background.")

    async def test_mobile_selection_quick_reply(self):
        tid = await self.open_chat(mobile=True)
        self.set_reply("The cached map will be used.")
        await self.fill("#composer-input", "Keep this note")
        await self.select_phrase()
        await self.wait("q('.selection-quick-reply')?.textContent === 'OK' && "
                        "q('.selection-toolbar').scrollWidth <= q('.selection-toolbar').clientWidth && "
                        "q('.selection-copy').getBoundingClientRect().right <= innerWidth")
        await self.click(".selection-quick-reply", touch=True)
        await self.wait("!q('.selection-toolbar') && getSelection().isCollapsed")
        await self.wait("q('#messages-container').textContent.includes('The cached map will be used.')")
        self.assertEqual(await self.composer_value(), "Keep this note")
        sent = self.api(f"/api/threads/{tid}/messages")["messages"][-2]
        self.assertEqual(sent["content"], "OK")
        self.assertEqual(sent["reply_to"]["message_id"], "msg_answer")
        self.assertEqual(sent["reply_to"]["excerpt"], self.phrase)
        self.assertNotIn("block_index", sent["reply_to"])

    async def test_selection_reply_and_explain(self):
        tid = await self.open_chat()
        await self.choose_theme("light", via_js=True)
        block = f"q('{self.block}')"
        await self.wait(f"getComputedStyle({block}, '::before').content === 'none'")
        x, y = await self.point_inside(self.block)
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": x, "y": y})
        await self.wait(f"getComputedStyle({block}, '::before').content !== 'none' && "
                        f"getComputedStyle({block}.querySelector('.block-hover-bar')).opacity === '1'")
        await self.capture("01-light-hover.png")
        await self.choose_theme("dark", via_js=True)
        await self.select_phrase(drag=True)
        await self.wait("q('.selection-toolbar').getBoundingClientRect().bottom < "
                        "getSelection().getRangeAt(0).getBoundingClientRect().top")
        await self.capture("02-dark-selection.png")
        await self.cdp.eval_js("""(() => {
            document.addEventListener("copy", e => { window.nativeCopy = !e.defaultPrevented }, {once: true});
            Object.defineProperty(navigator, "clipboard", {
                configurable: true, value: { writeText: async text => { window.copied = text } },
            });
        })()""")
        await self.press("c", 67, modifiers=2)
        await self.wait("window.nativeCopy")
        await self.click(".selection-copy")
        await self.wait(f"window.copied === '{self.phrase}' && !q('.selection-toolbar')")
        await self.select_phrase()
        await self.click(".selection-reply")
        await self.wait("document.activeElement === q('#composer-input') && "
                        f"q('#composer-reply-bar .composer-reply-excerpt').textContent === '{self.phrase}'")
        self.set_reply("The map stays visible during the refresh.")
        await self.fill("#composer-input", "Can I still pan the map while it refreshes?")
        await self.click("#btn-send")
        await self.wait("q('#messages-container').textContent.includes('The map stays visible')")
        path = f"/api/threads/{tid}/messages"
        sent = self.api(path)["messages"]
        self.assertEqual(sent[-2]["reply_to"]["message_id"], "msg_answer")
        self.assertEqual(sent[-2]["reply_to"]["excerpt"], self.phrase)

        self.set_reply("### Two steps, one map\n\n**Stale** means the cached map may be out of date. "
                       "The app draws it immediately.\n\n**Revalidate** means asking the server whether "
                       "the map has changed. Only a newer version needs to be downloaded.", hold=True, stream=True)
        await self.select_phrase()
        await self.click(".selection-explain")
        await self.wait("q('#worker-messages-container .is-streaming .msg-bubble')?.textContent.includes('Two steps')")
        (self.root / "release").touch()
        await self.wait("!q('#worker-messages-container .is-streaming') && "
                        "q('#worker-messages-container').textContent.includes('Two steps')")
        wid = await self.cdp.eval_js("location.hash.split('/').pop()")
        self.assertNotEqual(tid, wid)
        self.assertEqual(self.api(f"/api/threads/{wid}")["thread"]["workspace_mode"], "shared")
        await self.visible("#messages-container")
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": 850, "y": 36})
        await self.capture("03-dark-sidebar.png")
        await self.choose_theme("light", via_js=True)
        await self.capture("04-light-sidebar.png")
        await self.cdp.eval_js("""getSelection().selectAllChildren(
            document.querySelector('#worker-messages-container .role-assistant p'))""")
        await self.wait("q('.selection-reply') && q('.selection-quick-reply') && !q('.selection-explain')")
        await self.cdp.eval_js("getSelection().removeAllRanges()")
        await self.wait("!q('.selection-toolbar')")

        self.set_reply("The saved map acts as a local fallback.")
        await self.cdp.eval_js(f"document.querySelector('{self.block} .block-more-btn').click()")
        await self.wait(f"{block}.classList.contains('has-menu-open') && "
                        f"getComputedStyle({block}, '::before').content !== 'none' && "
                        f"getComputedStyle({block}).backgroundColor === 'rgba(0, 0, 0, 0)'")
        await self.click(".block-more-explain")
        await self.wait("q('#worker-messages-container').textContent.includes('local fallback') && "
                        "!q('#worker-messages-container .is-streaming')")
        second = await self.cdp.eval_js("location.hash.split('/').pop()")
        self.assertNotEqual(second, wid)
        brief = self.api(f"/api/threads/{second}/messages")["messages"][0]["content"]
        self.assertIn("Show the saved version", brief)
        self.assertNotIn("Trail closures", brief)
        self.assertEqual([m["id"] for m in self.api(path)["messages"]], [m["id"] for m in sent])

    async def test_mobile_selection_and_dismissal(self):
        await self.open_chat(mobile=True)
        await self.cdp.eval_js("window.TerraceI18n.setLang('zh')")
        await self.select_phrase()
        await self.wait("q('.selection-explain').textContent === '在 Worker 中解释' && "
                        "q('.selection-quick-reply').textContent === '可以' && "
                        "q('.selection-toolbar').scrollWidth <= q('.selection-toolbar').clientWidth && "
                        "q('.selection-toolbar').getBoundingClientRect().left >= 0 && "
                        "q('.selection-toolbar').getBoundingClientRect().right <= innerWidth")
        await self.press("Escape", 27)
        await self.wait("!q('.selection-toolbar')")
        await self.select_phrase()
        await self.cdp.eval_js("document.querySelector('#messages-container').dispatchEvent(new Event('scroll'))")
        await self.wait("!q('.selection-toolbar')")
        await self.select_phrase()
        await self.cdp.eval_js("""getSelection().extend(document.querySelector('[data-msg-id=msg_prompt] p').firstChild, 1)""")
        await self.wait("!q('.selection-toolbar')")
        await self.select_phrase()
        await self.click(".selection-reply", touch=True)
        await self.wait(f"q('#composer-reply-bar .composer-reply-excerpt').textContent === '{self.phrase}'")
