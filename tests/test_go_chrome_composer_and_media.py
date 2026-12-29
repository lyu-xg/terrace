"""Composer layout, attachments, recording, and media previews."""

from __future__ import annotations

import asyncio
import base64
import io
import json
import os
import sqlite3
import tempfile
import time
import urllib.request
import struct
import zipfile
import zlib
from contextlib import closing
from datetime import datetime, timedelta, timezone
from pathlib import Path

from tests import go_chrome_harness
from tests.go_chrome_harness import HTTP, MOV, MP4, WEBM, solid_png


class GoChromeComposerAndMediaTest(go_chrome_harness.GoChromeTest):
    async def test_mobile_coordinator_clears_on_send_and_steer(self):
        tid = self.new_project("Mobile composer")["coordinator"]["id"]
        await self.open(390, 844, mobile=True, thread=tid)
        self.set_reply("Finished", hold=True)
        await self.stage_composer_image()
        await self.check_send_frames(tid, "", "Send the image", mobile=True)
        await self.wait("q('#btn-send').classList.contains('is-steer-mode')")
        await self.check_send_frames(tid, "", "Steer the running turn", mobile=True)
        (self.root / "release").touch()

    async def test_desktop_worker_clears_on_send_and_steer(self):
        project = self.new_project("Worker composer")["project"]["id"]
        tid = self.api(f"/api/projects/{project}/threads", "POST", {
            "title": "Drafts", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        await self.open(thread=tid)
        await self.fill("#composer-input", "Coordinator draft")
        self.set_reply("Finished", hold=True)
        await self.check_send_frames(tid, "worker-", "Start the worker")
        await self.wait("q('#worker-btn-send').classList.contains('is-steer-mode')")
        await self.check_send_frames(tid, "worker-", "Steer the worker")
        (self.root / "release").touch()
        self.assertEqual(await self.composer_value("#composer-input"), "Coordinator draft")

    async def test_desktop_coordinator_clears_on_queue(self):
        project = self.new_project("Coordinator queue")
        tid = project["coordinator"]["id"]
        self.api(f"/api/projects/{project['project']['id']}", "PATCH", {"coordinator_running_mode": "queue"})
        self.set_reply("Finished", hold=True)
        self.addCleanup((self.root / "release").touch)
        self.api(f"/api/threads/{tid}/messages", "POST", {"content": "Keep the Coordinator running"})
        await self.open(thread=tid)
        await self.wait("q('#btn-send').classList.contains('is-queue-mode')")
        await self.check_send_frames(tid, "", "Queue another message", queued=True)

    async def check_send_frames(self, tid, prefix, text, *, mobile=False, queued=False):
        draft = text + "\nSecond line\nThird line"
        await self.fill(f"#{prefix}composer-input", draft)
        stored_files = await self.cdp.eval_js(f"localStorage.getItem('terrace_draft_attachments_{tid}')")
        # Hold the real POST so even a loopback server paints the optimistic state.
        await self.cdp.eval_js(f"""(() => {{
            const el = id => document.getElementById({json.dumps(prefix)} + id);
            const readComposerValue = {self.COMPOSER_VALUE_JS};
            const input = el('composer-input');
            const draftKey = 'terrace_draft_' + {json.dumps(tid)};
            const filesKey = 'terrace_draft_attachments_' + {json.dumps(tid)};
            const fetchOriginal = window.fetch;
            const frames = window.sendFrames = [];
            window.releaseResponse = null;
            window.fetch = async (url, init) => {{
                if (init?.method !== 'POST' || !String(url).endsWith('/messages')) return fetchOriginal(url, init);
                window.fetch = fetchOriginal;
                function sample() {{
                    const row = [...el('messages-container').querySelectorAll('.role-user')]
                        .find(node => node.textContent.includes({json.dumps(text)}));
                    frames.push({{
                        optimistic: !!row?.dataset.optimistic,
                        confirmed: !!row && !row.dataset.optimistic,
                        queued: el('composer-queue').textContent.includes({json.dumps(text)}),
                        value: readComposerValue(input), height: input.style.height, saved: localStorage.getItem(draftKey),
                        files: localStorage.getItem(filesKey), chips: el('composer-attachments').childElementCount,
                    }});
                    window.sampleFrame = requestAnimationFrame(sample);
                }}
                sample();
                await new Promise(resolve => window.releasePost = resolve);
                const response = await fetchOriginal(url, init);
                await new Promise(resolve => window.releaseResponse = resolve);
                return response;
            }};
        }})()""")
        if mobile:
            await self.click(f"#{prefix}btn-send", touch=True)
        else:
            await self.press("Enter", 13)
        await self.wait("sendFrames.length >= 4")
        if not queued:
            self.assertTrue(await self.cdp.eval_js("sendFrames.some(f => f.optimistic)"))
        pending_frames = await self.cdp.eval_js("sendFrames")
        self.assertTrue(all(f["saved"] == draft and f["files"] == stored_files for f in pending_frames))
        await self.cdp.eval_js("window.releasePost()")
        if queued:
            await self.wait("sendFrames.some(f => f.queued)")
            (self.root / "release").touch()
        await self.wait("sendFrames.filter(f => f.confirmed).length >= 3")
        await self.wait("window.releaseResponse && sendFrames.at(-1).saved === null && sendFrames.at(-1).files === null")
        await self.cdp.eval_js("window.releaseResponse()")
        await self.wait(f"!q('#{prefix}btn-send').disabled")
        frames = await self.cdp.eval_js("cancelAnimationFrame(window.sampleFrame); sendFrames")
        for frame in frames:
            self.assertEqual((frame["value"], frame["height"], frame["chips"]), ("", "", 0), frame)

    async def hold_message_post(self):
        await self.cdp.eval_js("""(() => {
            const original = window.fetch;
            window.fetch = (url, init) => {
                if (init?.method !== 'POST' || !String(url).endsWith('/messages')) return original(url, init);
                window.fetch = original;
                return new Promise((resolve, reject) => {
                    window.releasePost = () => resolve(original(url, init));
                    window.deliverWithoutResponse = async () => {
                        const response = await original(url, init);
                        return (await response.json()).action;
                    };
                    window.failPost = status => {
                        if (status) resolve(new Response(JSON.stringify({error: 'Fixture rejection'}), {status}));
                        else reject(new TypeError('Fixture rejection'));
                    };
                });
            };
        })()""")

    async def test_reload_recovers_pending_text_and_attachments(self):
        tid = self.new_project("Reload composer")["coordinator"]["id"]
        await self.open(thread=tid)
        await self.stage_composer_image()
        draft = "  Retry after reload\nwith original spacing  "
        await self.fill("#composer-input", draft)
        files = f"localStorage.getItem('terrace_draft_attachments_{tid}')"
        original_files = await self.cdp.eval_js(files)
        self.assertTrue(original_files)
        await self.hold_message_post()
        await self.click("#btn-send")
        await self.wait("q('.role-user[data-optimistic]') && !val('#composer-input') && !q('#composer-attachments').childElementCount")
        await self.cdp.reload()
        await self.wait(f"val('#composer-input') === {json.dumps(draft)} && q('#composer-attachments img')?.naturalWidth")
        self.assertEqual(await self.cdp.eval_js(files), original_files)
        self.assertFalse(await self.cdp.eval_js("!!document.querySelector('.role-user')"))
        await self.click("#btn-send")
        await self.wait(f"q('.role-user:not([data-optimistic]) img') && !localStorage.getItem('terrace_draft_{tid}') && !{files}")

    async def test_rejected_send_restores_after_another_client_sends_same_text(self):
        tid = self.new_project("Similar messages")["coordinator"]["id"]
        await self.open(thread=tid)
        await self.fill("#composer-input", "Same text")
        await self.hold_message_post()
        await self.click("#btn-send")
        await self.wait("q('.role-user[data-optimistic]') && !val('#composer-input')")
        # The other client's real message looks like our echo until our POST is rejected.
        self.api(f"/api/threads/{tid}/messages", "POST", {"content": "Same text"})
        await self.wait(f"q('.role-user:not([data-optimistic])') && !localStorage.getItem('terrace_draft_{tid}')")
        await self.cdp.eval_js("window.failPost(409)")
        await self.wait(f"val('#composer-input') === 'Same text' && localStorage.getItem('terrace_draft_{tid}') === 'Same text'")

    async def test_confirmation_preserves_retyped_text_and_new_attachment(self):
        tid = self.new_project("Next draft")["coordinator"]["id"]
        await self.open(thread=tid)
        await self.stage_composer_image()
        await self.fill("#composer-input", "Same wording")
        await self.hold_message_post()
        await self.click("#btn-send")
        await self.wait("q('.role-user[data-optimistic]') && !val('#composer-input')")
        await self.fill("#composer-input", "Same wording")
        files = f"localStorage.getItem('terrace_draft_attachments_{tid}')"
        self.assertIsNone(await self.cdp.eval_js(files))
        file = self.root / "next.txt"
        file.write_text("Attachment for the next message")
        await self.stage_composer_files([file])
        await self.wait(f"JSON.parse({files})?.[0]?.filename === 'next.txt'")
        next_files = await self.cdp.eval_js(files)
        await self.cdp.eval_js("window.releasePost()")
        await self.wait("q('.role-user:not([data-optimistic]) img') && !q('#btn-send').disabled")
        self.assertEqual(await self.cdp.eval_js(f"localStorage.getItem('terrace_draft_{tid}')"), "Same wording")
        self.assertEqual(await self.cdp.eval_js(files), next_files)
        self.assertEqual(await self.composer_value("#composer-input"), "Same wording")

    async def test_inflight_failure_restores_only_its_thread(self):
        project = self.new_project("Thread drafts")
        tid = project["coordinator"]["id"]
        other = self.api(f"/api/projects/{project['project']['id']}/threads", "POST", {
            "title": "Other thread", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        await self.open(390, 844, mobile=True, thread=tid)
        await self.fill("#composer-input", "Restore this thread")
        await self.hold_message_post()
        await self.click("#btn-send", touch=True)
        await self.wait("q('.role-user[data-optimistic]') && !val('#composer-input')")
        await self.cdp.eval_js(f"location.hash = '#thread/{other}'")
        await self.wait("q('#active-thread-title').textContent === 'Other thread'")
        await self.fill("#composer-input", "Keep this other draft")
        await self.cdp.eval_js("window.failPost(500)")
        await self.wait("document.body.textContent.includes('Fixture rejection')")
        self.assertEqual(await self.composer_value("#composer-input"), "Keep this other draft")
        await self.cdp.eval_js(f"location.hash = '#thread/{tid}'")
        await self.wait("val('#composer-input') === 'Restore this thread' && !q('.role-user')")

    async def test_cross_project_echo_confirms_send_before_post_failure(self):
        await self.check_cross_project_echo("started")

    async def test_cross_project_queue_echo_confirms_send_before_post_failure(self):
        await self.check_cross_project_echo("queued")

    async def test_cross_project_dequeue_of_older_copy_preserves_pending_draft(self):
        sender = self.new_project("Sender")["coordinator"]["id"]
        other = self.new_project("Other")["coordinator"]["id"]
        self.set_reply("Finished", hold=True)
        self.addCleanup((self.root / "release").touch)
        path = f"/api/threads/{sender}/messages"
        self.api(path, "POST", {"content": "Keep this turn running"})
        text = "Send these notes"
        earlier = self.api(path, "POST", {"content": text, "mode": "queue"})["queued_item"]
        await self.open(thread=sender)
        await self.wait(f"q('#composer-queue').textContent.includes({json.dumps(text)})")
        await self.fill("#composer-input", text)
        await self.hold_message_post()
        await self.click("#btn-send")
        await self.wait("window.failPost && !val('#composer-input')")
        await self.cdp.eval_js(f"location.hash = '#thread/{other}'")
        await self.wait("q('#project-switcher-name').innerText === 'Other' && !q('#app').dataset.projectLoad")
        await self.fill("#composer-input", "Draft for Other")

        async with self.websocket() as ws:
            (self.root / "release").touch()
            event = await self.event(ws, "message.created", lambda d: d.get("queue_ids") == [earlier["id"]])
            self.assertEqual(event["message"]["content"], text)
        # Wait for a subsequent broadcast in the browser before inspecting its draft.
        self.api(f"/api/threads/{other}/messages", "POST", {"content": "Other project is active"})
        await self.wait("q('#message-list').textContent.includes('Other project is active')")
        stored = f"localStorage.getItem('terrace_draft_{sender}')"
        self.assertEqual(await self.cdp.eval_js(stored), text)
        await self.cdp.eval_js("window.failPost(503)")
        await self.wait("q('#toast-container').textContent.includes('Fixture rejection')")
        self.assertEqual(await self.composer_value("#composer-input"), "Draft for Other")
        await self.cdp.eval_js(f"location.hash = '#thread/{sender}'")
        await self.wait(f"val('#composer-input') === {json.dumps(text)}")

    async def check_cross_project_echo(self, action):
        project = self.new_project("Sender")
        pid = project["project"]["id"]
        other = self.new_project("Other")["coordinator"]["id"]
        self.set_reply("Finished", hold=True)
        self.addCleanup((self.root / "release").touch)
        if action == "queued":
            sender, prefix = project["coordinator"]["id"], ""
            self.api(f"/api/projects/{pid}", "PATCH", {"coordinator_running_mode": "queue"})
            self.api(f"/api/threads/{sender}/messages", "POST", {"content": "Keep the Coordinator running"})
        else:
            sender = self.api(f"/api/projects/{pid}/threads", "POST", {
                "title": "Sender worker", "workspace_mode": "shared", "auto_start": False,
            })["thread"]["id"]
            prefix = "worker-"
        await self.open(thread=sender)
        if action == "queued":
            await self.wait("q('#btn-send').classList.contains('is-queue-mode')")
        stored = f"localStorage.getItem('terrace_draft_{sender}')"
        text = f"Delivery in Sender: {action}"
        await self.fill(f"#{prefix}composer-input", text)
        await self.hold_message_post()
        await self.click(f"#{prefix}btn-send")
        await self.wait(f"window.failPost && !val('#{prefix}composer-input') && {stored} === {json.dumps(text)}")

        await self.cdp.eval_js(f"location.hash = '#thread/{other}'")
        await self.wait("q('#project-switcher-name').innerText === 'Other' && !q('#app').dataset.projectLoad")
        await self.fill("#composer-input", "Draft for Other")
        self.assertEqual(await self.cdp.eval_js("window.deliverWithoutResponse()"), action)
        try:
            # The real server echoes the message or queue while the POST is still held.
            await self.wait(f"{stored} === null")
        finally:
            await self.cdp.eval_js("window.failPost(503)" if action == "started" else "window.failPost()")
        await self.cdp.eval_js("new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))")
        self.assertNotIn("Fixture rejection", await self.cdp.eval_js("document.querySelector('#toast-container').innerText"))
        self.assertEqual(await self.composer_value("#composer-input"), "Draft for Other")
        self.assertNotIn(text, await self.cdp.eval_js("document.querySelector('#message-list').innerText"))
        self.assertIsNone(await self.cdp.eval_js(stored))

        await self.cdp.eval_js(f"location.hash = '#thread/{sender}'")
        await self.wait("q('#project-switcher-name').innerText === 'Sender' && !q('#app').dataset.projectLoad")
        if prefix:
            await self.wait("q('#worker-active-thread-title').innerText === 'Sender worker'")
        self.assertEqual(await self.composer_value(f"#{prefix}composer-input"), "")

    async def test_failed_send_restores_untouched_draft_and_attachments(self):
        tid = self.new_project("Failed send")["coordinator"]["id"]
        self.seed_unread_transcript(tid, [
            ("msg_source", "assistant", "Original quote", []),
            ("msg_other", "assistant", "Another quote", []),
        ])
        await self.open(thread=tid)
        draft = "  Retry this message\nwith its original spacing  "
        files = f"localStorage.getItem('terrace_draft_attachments_{tid}')"
        excerpt = "document.querySelector('.composer-reply-excerpt')?.textContent"
        for edit, status in (("untouched", 422), ("untouched", 503), ("new draft", 500),
                             ("typed then deleted", 400), ("new quote", 503), ("new file", 422)):
            with self.subTest(edit=edit, status=status):
                if not await self.cdp.eval_js(files):
                    await self.stage_composer_image()
                original_files = await self.cdp.eval_js(files)
                self.assertTrue(original_files)
                await self.cdp.eval_js("document.querySelector('[data-msg-id=msg_source] .block-reply-btn').click()")
                await self.fill("#composer-input", draft)
                await self.hold_message_post()
                await self.click("#btn-send")
                await self.wait("q('.role-user[data-optimistic]') && !val('#composer-input') && !q('#composer-attachments').childElementCount")
                self.assertIsNone(await self.cdp.eval_js(excerpt))
                expected_files = original_files if edit == "untouched" else None
                if edit == "new file":
                    file = self.root / "next.txt"
                    file.write_text("Next attachment")
                    await self.stage_composer_files([file])
                    await self.wait(f"JSON.parse({files})?.[0]?.filename === 'next.txt'")
                    expected_files = await self.cdp.eval_js(files)
                elif edit == "new quote":
                    await self.cdp.eval_js("document.querySelector('[data-msg-id=msg_other] .block-reply-btn').click()")
                elif edit != "untouched":
                    await self.fill("#composer-input", edit)
                    if edit == "typed then deleted":
                        await self.select_all_active()
                        await self.press("Backspace", 8)
                await self.cdp.eval_js(f"window.failPost({status})")
                await self.wait("!q('.role-user') && !q('#btn-send').disabled")
                expected = {"untouched": draft, "new draft": edit}.get(edit, "")
                quote = {"untouched": "Original quote", "new quote": "Another quote"}.get(edit)
                self.assertEqual(await self.cdp.eval_js(excerpt), quote)
                self.assertEqual(await self.composer_value("#composer-input"), expected)
                self.assertEqual(await self.cdp.eval_js(f"localStorage.getItem('terrace_draft_{tid}')"), expected or None)
                self.assertEqual(await self.cdp.eval_js(files), expected_files)
                self.assertEqual(await self.cdp.eval_js("document.querySelector('#composer-attachments').childElementCount"),
                                 int(expected_files is not None))

    async def test_ime_candidate_enter_keeps_composer(self):
        tid = self.new_project("Chinese composition")["coordinator"]["id"]
        await self.open(thread=tid)
        await self.focus("#composer-input")
        await self.cdp.send("Input.imeSetComposition", {"text": "你好", "selectionStart": 2, "selectionEnd": 2})
        for flags in ({"isComposing": True}, {"keyCode": 229}):
            handled = await self.cdp.eval_js(f"""document.activeElement.dispatchEvent(new KeyboardEvent('keydown', {{
                key: 'Enter', bubbles: true, cancelable: true, ...{json.dumps(flags)}
            }}))""")
            self.assertTrue(handled)
            self.assertEqual(await self.composer_value("#composer-input"), "你好")
        await self.cdp.send("Input.insertText", {"text": "你好"})
        # Reproduce WebKit's ordering, with both composition flags cleared on Enter.
        await self.cdp.eval_js("""(() => {
            const input = document.activeElement;
            input.dispatchEvent(new CompositionEvent('compositionend', {bubbles: true, data: '你好'}));
            input.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', keyCode: 13, bubbles: true, cancelable: true}));
        })()""")
        self.assertFalse(await self.cdp.eval_js("!!document.querySelector('.role-user')"))
        self.assertEqual(await self.composer_value("#composer-input"), "你好")
        self.assertEqual(await self.cdp.eval_js(f"localStorage.getItem('terrace_draft_{tid}')"), "你好")
        await self.cdp.eval_js("new Promise(resolve => setTimeout(resolve, 75))")
        await self.press("Enter", 13)
        await self.wait("q('.role-user')?.textContent.includes('你好') && !val('#composer-input')")

    async def test_contenteditable_composer_editing_paste_toolbar_slash_and_dual_pane(self):
        project = self.new_project("Editable composer")
        pid, coord = project["project"]["id"], project["coordinator"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Composer worker", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        await self.open(1440, 900, thread=worker)
        await self.wait("q('#composer-input')?.checkVisibility() && q('#worker-composer-input')?.checkVisibility()")

        # 1. Markup & ARIA contract on both Coordinator and cloned Worker panes.
        for sel, expected_controls in (
            ("#composer-input", "composer-slash-menu"),
            ("#worker-composer-input", "worker-composer-slash-menu"),
        ):
            attrs = await self.cdp.eval_js(f"""(() => {{
                const el = document.querySelector({json.dumps(sel)});
                return {{
                    tag: el.tagName,
                    ceAttr: el.getAttribute('contenteditable'),
                    ceProp: el.contentEditable,
                    role: el.getAttribute('role'),
                    multiline: el.getAttribute('aria-multiline'),
                    tabindex: el.getAttribute('tabindex'),
                    inForm: Boolean(el.closest('form')),
                    hasName: el.hasAttribute('name'),
                    hasAutocomplete: el.hasAttribute('autocomplete'),
                    hasRows: el.hasAttribute('rows'),
                    controls: el.getAttribute('aria-controls'),
                    ariaAutocomplete: el.getAttribute('aria-autocomplete'),
                    haspopup: el.getAttribute('aria-haspopup'),
                    placeholder: el.getAttribute('data-placeholder'),
                    ariaPlaceholder: el.getAttribute('aria-placeholder'),
                    ariaLabel: el.getAttribute('aria-label'),
                    empty: el.matches(':empty'),
                    beforeContent: getComputedStyle(el, '::before').content,
                }};
            }})()""")
            self.assertEqual(attrs["tag"], "DIV", attrs)
            self.assertEqual(attrs["ceAttr"], "plaintext-only", attrs)
            self.assertEqual(attrs["ceProp"], "plaintext-only", attrs)
            self.assertEqual(attrs["role"], "textbox", attrs)
            self.assertEqual(attrs["multiline"], "true", attrs)
            self.assertEqual(attrs["tabindex"], "0", attrs)
            self.assertFalse(attrs["inForm"], attrs)
            self.assertFalse(attrs["hasName"], attrs)
            self.assertFalse(attrs["hasAutocomplete"], attrs)
            self.assertFalse(attrs["hasRows"], attrs)
            self.assertEqual(attrs["controls"], expected_controls, attrs)
            self.assertEqual(attrs["ariaAutocomplete"], "list", attrs)
            self.assertEqual(attrs["haspopup"], "listbox", attrs)
            self.assertTrue(attrs["placeholder"], attrs)
            self.assertEqual(attrs["placeholder"], attrs["ariaPlaceholder"], attrs)
            self.assertEqual(attrs["placeholder"], attrs["ariaLabel"], attrs)
            self.assertTrue(attrs["empty"], attrs)
            self.assertIn(attrs["placeholder"], attrs["beforeContent"], attrs)

        # 2. Empty-state placeholder normalization after typing and deleting all text via Backspace.
        await self.focus("#composer-input")
        await self.type_text("a")
        await self.wait("val('#composer-input') === 'a' && q('#btn-send').classList.contains('is-ready')")
        self.assertEqual(await self.cdp.eval_js(f"localStorage.getItem('terrace_draft_{coord}')"), "a")
        await self.press("Backspace", 8)
        await self.wait("val('#composer-input') === '' && !q('#btn-send').classList.contains('is-ready')")
        empty_state = await self.cdp.eval_js("""(() => {
            const el = document.querySelector('#composer-input');
            return {
                childCount: el.childNodes.length,
                emptyMatch: el.matches(':empty'),
                beforeContent: getComputedStyle(el, '::before').content,
                height: el.style.height,
                saved: localStorage.getItem('terrace_draft_' + """ + json.dumps(coord) + """),
            };
        })()""")
        self.assertEqual(empty_state["childCount"], 0, empty_state)
        self.assertTrue(empty_state["emptyMatch"], empty_state)
        self.assertIn("Message Coordinator", empty_state["beforeContent"], empty_state)
        self.assertEqual(empty_state["height"], "", empty_state)
        self.assertIsNone(empty_state["saved"], empty_state)

        # 3. Multi-line Shift+Enter (including trailing newline + Backspace) and Enter send.
        await self.type_text("Line one")
        await self.press("Enter", 13, modifiers=8)
        await self.wait("val('#composer-input') === 'Line one\\n'")
        await self.press("Backspace", 8)
        await self.wait("val('#composer-input') === 'Line one'")
        await self.press("Enter", 13, modifiers=8)
        await self.type_text("Line two")
        await self.wait("val('#composer-input') === 'Line one\\nLine two'")
        self.assertEqual(await self.cdp.eval_js(f"localStorage.getItem('terrace_draft_{coord}')"), "Line one\nLine two")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#composer-input').innerText"), "Line one\nLine two")
        self.set_reply("Received two lines.")
        await self.press("Enter", 13)
        await self.wait("q('#messages-container').textContent.includes('Received two lines.') && val('#composer-input') === ''")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#composer-input').childNodes.length"), 0)
        sent_messages = [m["content"] for m in self.api(f"/api/threads/{coord}")["messages"] if m["role"] == "user"]
        self.assertEqual(sent_messages[-1], "Line one\nLine two")

        # 4. Genuine browser copy + paste of rich HTML is stripped to plain text (no rich DOM nodes).
        await self.cdp.eval_js("""(() => {
            const src = document.createElement('div');
            src.id = 'tmp-rich-copy-source';
            src.tabIndex = -1;
            src.style.cssText = 'position:fixed;top:0;left:0;z-index:9999;background:#fff;color:#000';
            src.innerHTML = '<b>Bold</b> <span style="color:red">Red</span><br><i>Italic</i>';
            document.body.appendChild(src);
            src.focus();
            const range = document.createRange();
            range.selectNodeContents(src);
            const sel = window.getSelection();
            sel.removeAllRanges();
            sel.addRange(range);
        })()""")
        copy_res = await self.cdp.send("Runtime.evaluate", {
            "expression": "document.execCommand('copy')",
            "userGesture": True,
            "returnByValue": True,
        })
        self.assertTrue(copy_res.get("result", {}).get("value"), copy_res)
        await self.cdp.eval_js("""(() => {
            document.getElementById('tmp-rich-copy-source')?.remove();
            const el = document.querySelector('#composer-input');
            window.__pasteProbe = null;
            el.addEventListener('paste', (e) => {
                window.__pasteProbe = {
                    trusted: e.isTrusted,
                    hasHtml: Boolean(e.clipboardData?.getData('text/html')),
                    plain: e.clipboardData?.getData('text/plain') || '',
                };
            }, { capture: true, once: true });
            el.focus();
        })()""")
        await self.cdp.send("Input.dispatchKeyEvent", {
            "type": "rawKeyDown", "key": "v", "code": "KeyV",
            "windowsVirtualKeyCode": 86, "modifiers": 2, "commands": ["paste"],
        })
        await self.cdp.send("Input.dispatchKeyEvent", {
            "type": "keyUp", "key": "v", "code": "KeyV",
            "windowsVirtualKeyCode": 86, "modifiers": 2,
        })
        await self.wait("window.__pasteProbe")
        paste_probe = await self.cdp.eval_js("window.__pasteProbe")
        self.assertTrue(paste_probe["trusted"], paste_probe)
        self.assertTrue(paste_probe["hasHtml"], paste_probe)
        await self.wait("val('#composer-input') === 'Bold Red\\nItalic'")
        self.assertEqual(await self.cdp.eval_js(f"localStorage.getItem('terrace_draft_{coord}')"), "Bold Red\nItalic")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#composer-input').innerText"), "Bold Red\nItalic")
        self.assertEqual(await self.cdp.eval_js("document.querySelectorAll('#composer-input b, #composer-input span, #composer-input i').length"), 0)

        # HTML-only paste under contenteditable="true" fallback also strips tags/styles cleanly.
        await self.fill("#composer-input", "")
        await self.cdp.eval_js("""(() => {
            const el = document.querySelector('#composer-input');
            el.setAttribute('contenteditable', 'true');
            el.focus();
            const dt = new DataTransfer();
            dt.setData('text/html', '<style>.bad{color:red}</style><p><strong>Alpha</strong></p><p><em>Beta</em></p>');
            el.dispatchEvent(new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true }));
        })()""")
        await self.wait("val('#composer-input') === 'Alpha\\nBeta'")
        self.assertEqual(await self.cdp.eval_js(f"localStorage.getItem('terrace_draft_{coord}')"), "Alpha\nBeta")
        self.assertEqual(await self.cdp.eval_js("document.querySelectorAll('#composer-input strong, #composer-input em, #composer-input style').length"), 0)
        await self.cdp.eval_js("document.querySelector('#composer-input').setAttribute('contenteditable', 'plaintext-only')")

        # 5. Image paste still attaches files into #composer-attachments.
        png_b64 = base64.b64encode(solid_png(16, 16)).decode("ascii")
        await self.cdp.eval_js(f"""(() => {{
            const el = document.querySelector('#composer-input');
            el.focus();
            const bytes = Uint8Array.from(atob({json.dumps(png_b64)}), c => c.charCodeAt(0));
            const file = new File([bytes], 'pasted.png', {{ type: 'image/png' }});
            const dt = new DataTransfer();
            dt.items.add(file);
            el.dispatchEvent(new ClipboardEvent('paste', {{ clipboardData: dt, bubbles: true, cancelable: true }}));
        }})()""")
        await self.wait("q('#composer-attachments img')?.naturalWidth === 16")
        await self.click("#composer-attachments .att-chip-rm")
        await self.wait("!q('#composer-attachments').childElementCount")

        # 6. Markdown toolbar formatting at active Selection/Range + focus + clean Undo.
        await self.fill("#composer-input", "hello world")
        await self.click("#btn-composer-md")
        await self.visible("#composer-md-toolbar")
        await self.cdp.eval_js("""(async () => {
            const mod = await import('./static/app/composer-input.js');
            const el = document.querySelector('#composer-input');
            el.focus();
            mod.setComposerSelection(el, 6, 11, 'forward');
        })()""")
        await self.click("#composer-md-toolbar [data-markdown-action='bold']")
        await self.wait("val('#composer-input') === 'hello **world**'")
        self.assertEqual(await self.cdp.eval_js("document.activeElement.id"), "composer-input")
        await self.click("#composer-md-toolbar [data-markdown-action='italic']")
        await self.wait("val('#composer-input') === 'hello ***world***'")
        await self.click("#composer-md-toolbar [data-markdown-action='code']")
        await self.wait("val('#composer-input') === 'hello ***`world`***'")
        await self.cdp.eval_js("document.execCommand('undo')")
        await self.wait("val('#composer-input') === 'hello ***world***'")
        self.assertEqual(await self.cdp.eval_js(f"localStorage.getItem('terrace_draft_{coord}')"), "hello ***world***")

        await self.fill("#composer-input", "item one")
        await self.click("#composer-md-toolbar [data-markdown-action='bullet']")
        await self.wait("val('#composer-input') === '- item one'")
        await self.click("#composer-md-toolbar [data-markdown-action='number']")
        await self.wait("val('#composer-input') === '1. item one'")
        await self.click("#composer-md-toolbar [data-markdown-action='task']")
        await self.wait("val('#composer-input') === '- [ ] item one'")
        await self.click("#btn-composer-md")

        # 7. Slash-command completion (Tab), typing argument, and Escape dismissal.
        await self.fill("#composer-input", "/mo")
        await self.visible("#composer-slash-menu")
        await self.press("Tab", 9)
        await self.wait("val('#composer-input') === '/model '")
        await self.type_text("demo")
        await self.wait("val('#composer-input') === '/model demo'")
        await self.press("Escape", 27)
        await self.wait("!q('#composer-slash-menu').checkVisibility()")
        self.assertEqual(await self.cdp.eval_js(f"localStorage.getItem('terrace_draft_{coord}')"), "/model demo")

        # 8. Draft persistence across reload + dual-pane worker composer independence.
        await self.fill("#composer-input", "Coordinator persisted draft")
        await self.fill("#worker-composer-input", "Worker persisted draft")
        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && val('#composer-input') === 'Coordinator persisted draft' && val('#worker-composer-input') === 'Worker persisted draft'")
        self.assertEqual(await self.cdp.eval_js(f"localStorage.getItem('terrace_draft_{coord}')"), "Coordinator persisted draft")
        self.assertEqual(await self.cdp.eval_js(f"localStorage.getItem('terrace_draft_{worker}')"), "Worker persisted draft")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#composer-input').innerText"), "Coordinator persisted draft")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#worker-composer-input').innerText"), "Worker persisted draft")

    async def test_composer_programmatic_focus_restores_caret_and_pointer_click_offset_zero(self):
        project = self.new_project("Focus caret")
        pid, coord = project["project"]["id"], project["coordinator"]["id"]
        other = self.api(f"/api/projects/{pid}/coordinators", "POST", {
            "title": "Other coordinator",
        })["thread"]["id"]
        self.seed_unread_transcript(coord, [
            ("msg_reply_target", "assistant", "Please review the draft.", []),
        ])
        await self.open(1440, 900, thread=coord)
        await self.wait("q('[data-msg-id=msg_reply_target]')")

        # 1. Existing draft loaded across thread switch -> clicking Reply appends at end (not offset 0).
        await self.fill("#composer-input", "hello")
        self.assertEqual(await self.cdp.eval_js(f"localStorage.getItem('terrace_draft_{coord}')"), "hello")
        await self.cdp.eval_js(f"location.hash = '#thread/{other}'")
        await self.wait("q('#active-thread-title').textContent === 'Other coordinator'")
        await self.cdp.eval_js(f"location.hash = '#thread/{coord}'")
        await self.wait("q('[data-msg-id=msg_reply_target]') && val('#composer-input') === 'hello'")
        await self.cdp.eval_js("document.activeElement?.blur?.()")
        await self.cdp.eval_js("document.querySelector('[data-msg-id=msg_reply_target] .block-reply-btn').click()")
        await self.wait("document.activeElement?.id === 'composer-input' && q('.composer-reply-excerpt')")
        await self.type_text(" world")
        await self.wait(f"localStorage.getItem('terrace_draft_{coord}') === 'hello world'")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#composer-input').innerText"), "hello world")

        # Clearing reply bar with focusInput keeps caret at the end as well.
        await self.click(".composer-reply-cancel")
        await self.wait("document.activeElement?.id === 'composer-input' && !q('.composer-reply-excerpt')")
        await self.type_text("!")
        await self.wait(f"localStorage.getItem('terrace_draft_{coord}') === 'hello world!'")
        self.set_reply("Ack.")
        await self.press("Enter", 13)
        await self.wait("q('#messages-container').textContent.includes('Ack.') && val('#composer-input') === ''")
        sent = [m["content"] for m in self.api(f"/api/threads/{coord}")["messages"] if m["role"] == "user"]
        self.assertEqual(sent[-1], "hello world!")

        # 2. Bare programmatic .focus() on unfocused reloaded draft still places caret at end.
        await self.fill("#composer-input", "hello")
        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && val('#composer-input') === 'hello'")
        await self.cdp.eval_js("document.querySelector('#composer-input').focus()")
        await self.wait("document.activeElement?.id === 'composer-input' && window.getSelection()?.focusOffset === 5")
        await self.type_text("X")
        await self.wait(f"localStorage.getItem('terrace_draft_{coord}') === 'helloX'")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#composer-input').innerText"), "helloX")

        # 3. Mouse click at offset 0 of an unfocused draft still places caret at offset 0.
        await self.fill("#composer-input", "hello")
        await self.cdp.eval_js("document.activeElement?.blur?.()")
        start_point = await self.cdp.eval_js("""(() => {
            const el = document.querySelector('#composer-input');
            const range = document.createRange();
            range.setStart(el.firstChild, 0);
            range.setEnd(el.firstChild, 1);
            const r = range.getBoundingClientRect();
            return { x: r.left + 1, y: r.top + r.height / 2 };
        })()""")
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", **start_point})
        for kind in ("mousePressed", "mouseReleased"):
            await self.cdp.send("Input.dispatchMouseEvent", {
                "type": kind, "button": "left", "clickCount": 1, **start_point,
            })
        await self.wait("document.activeElement?.id === 'composer-input'")
        await self.type_text("A")
        await self.wait(f"localStorage.getItem('terrace_draft_{coord}') === 'Ahello'")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#composer-input').innerText"), "Ahello")

        # 4. IME blur resets composing so Shift+Enter/Enter still work, and mid-composition paste is guarded.
        await self.fill("#composer-input", "")
        await self.cdp.eval_js("""(() => {
            const el = document.querySelector('#composer-input');
            el.focus();
            el.dispatchEvent(new CompositionEvent('compositionstart', { bubbles: true, data: '' }));
            el.blur();
            el.focus();
        })()""")
        await self.type_text("after blur")
        await self.press("Enter", 13, modifiers=8)
        await self.type_text("line two")
        await self.wait(f"localStorage.getItem('terrace_draft_{coord}') === 'after blur\\nline two'")

        await self.cdp.eval_js("""(() => {
            const el = document.querySelector('#composer-input');
            el.dispatchEvent(new CompositionEvent('compositionstart', { bubbles: true, data: '' }));
            const dt = new DataTransfer();
            dt.setData('text/plain', 'BLOCKED');
            el.dispatchEvent(new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true }));
            el.dispatchEvent(new CompositionEvent('compositionend', { bubbles: true, data: '' }));
        })()""")
        self.assertEqual(await self.cdp.eval_js(f"localStorage.getItem('terrace_draft_{coord}')"), "after blur\nline two")

    async def test_desktop_inline_agent_media(self):
        await self.check_inline_agent_media(1440, 900, max_height=380)

    async def test_mobile_inline_agent_media(self):
        await self.check_inline_agent_media(390, 844, max_height=280, mobile=True)

    async def check_inline_agent_media(self, width, height, *, max_height, mobile=False):
        project = self.new_project("Media")
        pid, tid = project["project"]["id"], project["coordinator"]["id"]
        workspace = self.scan / "media"
        chart = workspace / "chart#50%.png"
        chart.write_bytes(solid_png(256, 512))
        recording = workspace / "recording#50%23.webm"
        recording.write_bytes(WEBM)
        vector = workspace / "icon.svg"
        vector.write_text('<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"></svg>')
        reply = (
            f"![Chart](file://{chart})\n"
            f"![Recording]({recording.as_uri()})\n"
            f"![Vector]({vector.as_uri()})"
        )
        await self.open(width, height, mobile=mobile, thread=tid)
        self.set_reply(reply, hold=True, stream=True)
        await self.fill("#composer-input", "Show the chart and recording")
        async with self.websocket() as ws:
            await self.click("#btn-send", touch=mobile)
            await self.wait("q('.msg-wrap.is-streaming .md-media-img-btn img') && q('.msg-wrap.is-streaming video.md-media-video')")
            (self.root / "release").touch()
            done = await self.event(ws, "message.done", lambda data: data["thread_id"] == tid)
            self.assertEqual(done["message"]["content"], reply)

        selector = json.dumps(f'[data-msg-id="{done["message"]["id"]}"]')
        await self.wait(f"q({selector})?.querySelector('.md-media-video') && !q('.msg-wrap.is-streaming')")
        await self.wait("q('.role-assistant img[alt=Chart]')?.complete && q('.role-assistant img[alt=Chart]').naturalWidth > 0")
        await self.wait("q('.role-assistant video.md-media-video')?.readyState >= HTMLMediaElement.HAVE_METADATA")
        self.assertEqual(await self.cdp.eval_js("""(() => {
            const row = document.querySelector('.role-assistant');
            const video = row.querySelector('video.md-media-video');
            const src = new URL(video.src);
            const vector = row.querySelector('.file-ref-link');
            return {
                images: Array.from(row.querySelectorAll('img'), img => img.alt),
                buttons: Array.from(row.querySelectorAll('.file-ref-link'), btn => btn.textContent),
                vectorTag: vector.tagName,
                controls: video.controls, playsInline: video.playsInline, preload: video.preload,
                sourcePath: src.pathname, sourceFile: src.searchParams.get('path'),
                thread: src.searchParams.get('thread_id'),
            };
        })()"""), {
            "images": ["Chart"], "buttons": ["Vector"], "vectorTag": "SPAN",
            "controls": True, "playsInline": True, "preload": "metadata",
            "sourcePath": f"/api/projects/{pid}/files/raw",
            "sourceFile": recording.as_uri(), "thread": tid,
        })
        result = await self.cdp.eval_js("""(async () => {
            const video = document.querySelector('.role-assistant video.md-media-video');
            const res = await fetch(video.src, { headers: { Range: 'bytes=0-15' } });
            return [
                res.status, res.headers.get('Content-Range'), res.headers.get('Accept-Ranges'),
                res.headers.get('Content-Type'), res.headers.get('X-Content-Type-Options'),
                res.headers.get('Content-Disposition').startsWith('inline;'),
                Array.from(new Uint8Array(await res.arrayBuffer())),
            ];
        })()""")
        self.assertEqual(result, [206, f"bytes 0-15/{len(WEBM)}", "bytes", "video/webm", "nosniff", True, list(WEBM[:16])])

        async def check_overflow():
            self.assertEqual(await self.cdp.eval_js("""[
                innerWidth, innerHeight,
                document.documentElement.scrollWidth - document.documentElement.clientWidth,
                document.querySelector('#messages-container').scrollWidth - document.querySelector('#messages-container').clientWidth,
                document.querySelector('#fp-body').scrollWidth - document.querySelector('#fp-body').clientWidth,
            ]"""), [width, height, 0, 0, 0])

        media_heights = await self.cdp.eval_js("""Array.from(
            document.querySelectorAll('.role-assistant .md-media-figure :is(img, video)'),
            media => media.getBoundingClientRect().height
        )""")
        self.assertTrue(all(0 < measured <= max_height for measured in media_heights), media_heights)
        await check_overflow()
        image_button = ".role-assistant .md-media-img-btn"
        if mobile:
            await self.click(image_button, touch=True)
        else:
            # Activate the rendered button without sampling coordinates during layout changes.
            await self.cdp.eval_js(f"document.querySelector({json.dumps(image_button)}).click()")
        await self.wait("q('#modal-image').checkVisibility() && q('#img-modal-stage .preview-img-wrap img')?.naturalWidth > 0")
        await check_overflow()
        await self.click("#modal-image .modal-close", touch=mobile)
        await self.wait("!q('#modal-image').checkVisibility()")

        # Activate the preview control without a coordinate race while closing
        # the previous modal changes the transcript's viewport.
        await self.cdp.eval_js("document.querySelector('.role-assistant button.md-media-action').click()")
        await self.wait("q('#modal-file-preview').checkVisibility() && q('#fp-body .preview-video')?.readyState >= HTMLMediaElement.HAVE_METADATA")
        await self.visible("#fp-open-new")
        await self.visible("#fp-download")
        await check_overflow()
        await self.cdp.eval_js("""(async () => {
            const video = window.previewUnderTest = document.querySelector('#fp-body .preview-video');
            video.muted = true;
            await video.play();
        })()""")
        await self.wait("window.previewUnderTest.currentTime > 0.05 && !window.previewUnderTest.paused")
        await self.cdp.eval_js("window.previewUnderTest.currentTime = 2.5")
        await self.wait("!window.previewUnderTest.seeking && window.previewUnderTest.currentTime >= 2.5")
        await self.click("#modal-file-preview .modal-close", touch=mobile)
        await self.wait("""!q('#modal-file-preview').checkVisibility() && !q('#fp-body video') &&
            window.previewUnderTest.paused && !window.previewUnderTest.isConnected &&
            !window.previewUnderTest.hasAttribute('src') &&
            window.previewUnderTest.readyState === HTMLMediaElement.HAVE_NOTHING &&
            (window.previewUnderTest.networkState === HTMLMediaElement.NETWORK_EMPTY ||
             window.previewUnderTest.networkState === HTMLMediaElement.NETWORK_NO_SOURCE)""")
        await check_overflow()

    async def test_desktop_icon_downloads(self):
        await self.verify_icon_downloads(1440, 900)

    async def test_mobile_icon_downloads(self):
        await self.verify_icon_downloads(390, 844, mobile=True)

    async def verify_icon_downloads(self, width, height, *, mobile=False):
        project = self.new_project("Downloads")
        pid, tid = project["project"]["id"], project["coordinator"]["id"]
        project_path = f"/api/projects/{pid}"

        def upload(path, filename, data, **headers):
            request = urllib.request.Request(
                self.base + project_path + path, data=data,
                headers={"X-Filename": filename, "Content-Type": "application/octet-stream", **headers},
            )
            with HTTP.open(request, timeout=5) as response:
                return json.load(response)

        file_data = b"Transcript attachment\n"
        file = upload("/uploads", "message.txt", file_data, **{"X-Thread-ID": tid})["attachment"]
        image_data = solid_png(256, 256)
        image = upload("/uploads", "image.png", image_data, **{"X-Thread-ID": tid})["attachment"]
        library_data = solid_png(24, 24)
        library = upload("/library/upload", "library.png", library_data, **{"X-Title": "LongTitle" * 16})["item"]
        workspace = self.scan / "downloads"
        binary_data = b"\x00\x01\x02 Terrace file preview"
        (workspace / "payload.bin").write_bytes(binary_data)
        (workspace / "clip.webm").write_bytes(WEBM)
        self.set_reply("![Video](clip.webm)\n\n![Binary file](payload.bin)")
        await self.open(width, height, mobile=mobile, thread=tid)
        async with self.websocket() as ws:
            self.api(f"/api/threads/{tid}/messages", "POST", {
                "content": "Download these attachments", "attachment_ids": [file["id"], image["id"]],
            })
            await self.event(ws, "message.done", lambda event: event["thread_id"] == tid)
        await self.wait("q('.role-assistant .md-media-figure-video') && !q('.msg-wrap.is-streaming')")
        await self.visible(".role-user .msg-att-img-btn")

        async def wait_transcript_media_settled():
            # Language switches re-render message DOM, resetting <video> to its 150px default height
            # until metadata reloads and ResizeObserver re-pins the transcript bottom.
            await self.wait(
                "q('.role-assistant .md-media-figure-video video')?.readyState >= HTMLMediaElement.HAVE_METADATA && "
                "q('.role-user .msg-att-img-btn img')?.complete && "
                "q('.role-user .msg-att-img-btn img')?.naturalWidth > 0"
            )
            await self.cdp.eval_js(
                "new Promise(r => requestAnimationFrame(() => requestAnimationFrame(() => r(true))))"
            )

        await wait_transcript_media_settled()

        async def check_download(selector, endpoint, filename, data, label, theme, *, force=True, tab_from=None):
            await self.visible(selector)
            await self.wait(f"""(() => {{
                const node = q({json.dumps(selector)});
                const settled = el => {{
                    if (!el) return true;
                    const m = new DOMMatrix(getComputedStyle(el).transform);
                    return m.a === 1 && m.d === 1 && m.e === 0 && m.f === 0;
                }};
                return settled(node?.closest('.modal-card')) && settled(node?.closest('.project-page-panel')) && settled(node);
            }})()""")
            metrics = await self.cdp.eval_js(f"""(() => {{
                const link = document.querySelector({json.dumps(selector)});
                link.scrollIntoView({{block: 'center', inline: 'nearest'}});
                const icon = link.firstElementChild;
                const rect = link.getBoundingClientRect();
                const url = new URL(link.href);
                const name = link.closest(".msg-att-file")?.querySelector(".att-chip-name");
                const nameRect = name?.getBoundingClientRect();
                const projectPage = document.querySelector("#project-page:not(.hidden)");
                const scopes = [
                    document.documentElement, document.body, document.querySelector('#app'),
                    document.querySelector('#messages-container'),
                    ...document.querySelectorAll('.modal-backdrop:not(.hidden) .modal-card'),
                    projectPage, projectPage?.querySelector('.project-page-panel.active'),
                    projectPage?.querySelector('#library-list'),
                ].filter(area => area?.checkVisibility());
                return {{
                    viewport: [innerWidth, innerHeight],
                    overflow: Math.max(...scopes.map(area => area.scrollWidth - area.clientWidth)),
                    size: [rect.width, rect.height],
                    text: link.textContent.trim(),
                    label: link.getAttribute('aria-label'),
                    title: link.title,
                    children: link.childElementCount,
                    icon: icon?.tagName,
                    iconWidth: icon?.getBoundingClientRect().width,
                    iconDrawn: icon?.querySelector('path')?.getTotalLength() > 0 && getComputedStyle(icon).stroke !== 'none',
                    tabIndex: link.tabIndex,
                    nameHit: nameRect ? link.contains(document.elementFromPoint(
                        nameRect.left + nameRect.width / 2, nameRect.top + nameRect.height / 2,
                    )) : null,
                    viewBox: icon?.getAttribute('viewBox'),
                    decor: icon?.getAttribute('aria-hidden'),
                    theme: document.documentElement.dataset.theme,
                    sameOrigin: url.origin === location.origin,
                    endpoint: url.pathname,
                    force: url.searchParams.get('download'),
                    filename: link.download,
                }};
            }})()""")
            target = 44 if mobile else 32
            self.assertEqual(metrics, {
                "viewport": [width, height], "overflow": 0, "size": [target, target],
                "text": "", "label": label, "title": label, "children": 1,
                "icon": "svg", "iconWidth": 18, "iconDrawn": True, "viewBox": "0 0 24 24", "decor": "true",
                "tabIndex": 0, "nameHit": True if selector.startswith(".msg-att-file") else None,
                "theme": theme, "sameOrigin": True, "endpoint": endpoint,
                "force": "1" if force else None, "filename": filename,
            }, selector)

            if tab_from:
                await self.focus(tab_from)
            await self.press("Tab", 9)
            if tab_from:
                self.assertTrue(await self.cdp.eval_js(f"document.activeElement.matches({json.dumps(selector)})"))
            else:
                await self.focus(selector)
            self.assertTrue(await self.cdp.eval_js("""(() => {
                const active = document.activeElement;
                const style = getComputedStyle(active);
                return active.matches('.download-btn:focus-visible') &&
                    style.outlineStyle === 'solid' && style.outlineWidth === '2px';
            })()"""), selector)

            destination = Path(tempfile.mkdtemp(dir=self.root))
            await self.cdp.send("Browser.setDownloadBehavior", {"behavior": "allow", "downloadPath": str(destination)})
            if tab_from:
                await self.press("Enter", 13)
            else:
                await self.click(selector, touch=mobile)
            saved = destination / filename
            await self.wait_for_path(self.server, saved.is_file)
            self.assertEqual(saved.read_bytes(), data, selector)

        files_raw = project_path + "/files/raw"
        image_url = project_path + "/uploads/" + image["id"]
        library_url = project_path + "/library/" + library["id"] + "/download"
        for theme, label in (("light", "Download"), ("dark", "下载")):
            with self.subTest(theme=theme):
                if theme == "dark":
                    await self.choose_theme("dark", via_js=True)
                    await self.cdp.eval_js("document.querySelector('#btn-lang').click()")
                    await wait_transcript_media_settled()
                self.assertEqual(await self.cdp.eval_js("document.documentElement.lang"), "zh-CN" if theme == "dark" else "en")

                async def check(selector, endpoint, filename, data, *, named=True, **options):
                    expected_label = f"{label} {filename}" if named else label
                    await check_download(selector, endpoint, filename, data, expected_label, theme, **options)

                await check(".msg-att-file .download-btn", project_path + "/uploads/" + file["id"], "message.txt", file_data)
                await check(".msg-att-image .download-btn", image_url, "image.png", image_data, tab_from=".msg-att-img-btn")
                await self.click(".msg-att-img-btn", touch=mobile)
                await check("#img-modal-download", image_url, "image.png", image_data, named=False)
                await self.click("#modal-image .modal-close", touch=mobile)
                await self.wait("!q('#modal-image').checkVisibility()")

                await check(".md-media-figure-video .download-btn", files_raw, "clip.webm", WEBM)
                await self.click(".md-media-figure-video button.md-media-action", touch=mobile)
                await check("#fp-download", files_raw, "clip.webm", WEBM, named=False)
                await self.click("#modal-file-preview .modal-close", touch=mobile)
                await self.wait("!q('#modal-file-preview').checkVisibility()")
                await self.click(".role-assistant .file-ref-link", touch=mobile)
                await check("#fp-download", files_raw, "payload.bin", binary_data, named=False)
                await check("#fp-body .download-btn", files_raw, "payload.bin", binary_data)
                await self.click("#modal-file-preview .modal-close", touch=mobile)
                await self.wait("!q('#modal-file-preview').checkVisibility()")

                if mobile:
                    await self.open_phone_sidebar()
                await self.open_project_page_popup(touch=mobile)
                await self.click("#pp-tab-btn-library", touch=mobile)
                before = len(self.cdp.network_requests)
                await check("#library-list .download-btn", library_url, "library.png", library_data, force=False)
                detail_url = self.base + library_url.removesuffix("/download")
                self.assertNotIn(("Fetch", detail_url), self.cdp.network_requests[before:])
                self.assertFalse(await self.cdp.eval_js("document.querySelector('#modal-library').checkVisibility()"))
                await self.click("#library-list .info-card-title", touch=mobile)
                await check("#lib-modal-download", library_url, "library.png", library_data, named=False, force=False)
                await self.click("#modal-library .modal-close", touch=mobile)
                await self.wait("!q('#modal-library').checkVisibility()")
                await self.close_project_page_popup(touch=mobile)

    async def test_mobile_ios_standalone_pwa_downloads(self):
        project = self.new_project("IOSPwaDownloads")
        pid, tid = project["project"]["id"], project["coordinator"]["id"]
        project_path = f"/api/projects/{pid}"

        def upload(path, filename, data, **headers):
            request = urllib.request.Request(
                self.base + project_path + path, data=data,
                headers={"X-Filename": filename, "Content-Type": "application/octet-stream", **headers},
            )
            with HTTP.open(request, timeout=5) as response:
                return json.load(response)

        image_data = solid_png(320, 240)
        image = upload("/uploads", "designer_spec_sheet.png", image_data, **{"X-Thread-ID": tid})["attachment"]
        file_data = b"iOS standalone PWA attachment bytes\n"
        file_att = upload("/uploads", "spec-notes.txt", file_data, **{"X-Thread-ID": tid})["attachment"]
        library_data = solid_png(64, 64)
        library = upload("/library/upload", "library-sheet.png", library_data, **{"X-Title": "Spec Sheet"})["item"]

        workspace = self.scan / "iospwadownloads"
        binary_data = b"\x89TERRACE\x00binary-file-preview"
        (workspace / "design-preview.bin").write_bytes(binary_data)
        self.set_reply("![Design Binary](design-preview.bin)")

        await self.open(390, 844, mobile=True, thread=tid)
        async with self.websocket() as ws:
            self.api(f"/api/threads/{tid}/messages", "POST", {
                "content": "Download these iOS PWA files", "attachment_ids": [file_att["id"], image["id"]],
            })
            await self.event(ws, "message.done", lambda event: event["thread_id"] == tid)
        await self.wait("q('.role-assistant .file-ref-link') && !q('.msg-wrap.is-streaming')")
        await self.visible(".role-user .msg-att-img-btn")

        await self.cdp.send("Browser.setDownloadBehavior", {"behavior": "deny"})
        initial_href = await self.cdp.eval_js("""(() => {
            const mock = {
                canShareEnabled: true,
                nextError: null,
                shares: [],
                opens: [],
                aborts: 0,
                beforeUnloadCount: 0,
                initialHref: location.href,
            };
            window.__pwaMock = mock;
            window.addEventListener("beforeunload", () => { mock.beforeUnloadCount += 1; });
            Object.defineProperty(navigator, "standalone", { value: true, configurable: true });
            Object.defineProperty(navigator, "userAgent", {
                value: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_3 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148",
                configurable: true,
            });
            Object.defineProperty(navigator, "canShare", {
                value: (data) => Boolean(mock.canShareEnabled && data && Array.isArray(data.files) && data.files.length === 1),
                configurable: true,
                writable: true,
            });
            Object.defineProperty(navigator, "share", {
                value: async (data) => {
                    const errName = mock.nextError;
                    mock.nextError = null;
                    if (errName === "NotAllowedError") {
                        throw new DOMException("User gesture expired", "NotAllowedError");
                    }
                    if (errName === "AbortError") {
                        mock.aborts += 1;
                        throw new DOMException("Share canceled", "AbortError");
                    }
                    const file = data?.files?.[0];
                    const buf = new Uint8Array(await file.arrayBuffer());
                    let binary = "";
                    for (let i = 0; i < buf.length; i++) binary += String.fromCharCode(buf[i]);
                    mock.shares.push({
                        title: data.title,
                        name: file.name,
                        type: file.type,
                        size: file.size,
                        bytesB64: btoa(binary),
                    });
                },
                configurable: true,
                writable: true,
            });
            window.open = (...args) => {
                mock.opens.push(args);
                return null;
            };
            return mock.initialHref;
        })()""")
        after_load = len(self.cdp.network_requests)

        # 1. Image preview modal download (exact reported PNG flow).
        await self.click(".msg-att-img-btn", touch=True)
        await self.visible("#img-modal-download")
        await self.click("#img-modal-download", touch=True)
        await self.wait("window.__pwaMock.shares.length === 1")
        share0 = await self.cdp.eval_js("window.__pwaMock.shares[0]")
        self.assertEqual(share0["title"], "designer_spec_sheet.png")
        self.assertEqual(share0["name"], "designer_spec_sheet.png")
        self.assertEqual(share0["type"], "image/png")
        self.assertEqual(base64.b64decode(share0["bytesB64"]), image_data)

        # 2. NotAllowedError (expired gesture after slow fetch) -> one-tap Save/Share recovery toast above modal.
        await self.cdp.eval_js("window.__pwaMock.nextError = 'NotAllowedError'")
        await self.click("#img-modal-download", touch=True)
        await self.visible(".toast-download-ready .toast-action-btn")
        toast_metrics = await self.cdp.eval_js("""(() => {
            const toast = document.querySelector('.toast-download-ready');
            const text = toast.querySelector('.toast-download-text')?.textContent;
            const btn = toast.querySelector('.toast-action-btn');
            const toastRect = toast.getBoundingClientRect();
            const btnRect = btn.getBoundingClientRect();
            const hit = document.elementFromPoint(btnRect.left + btnRect.width / 2, btnRect.top + btnRect.height / 2);
            return {
                text,
                btnText: btn.textContent,
                inBounds: toastRect.left >= 0 && toastRect.right <= innerWidth && toastRect.top >= 0 && toastRect.bottom <= innerHeight,
                overflow: document.documentElement.scrollWidth - innerWidth,
                btnClickableAboveModal: btn === hit || btn.contains(hit),
            };
        })()""")
        self.assertEqual(toast_metrics, {
            "text": "Ready to save designer_spec_sheet.png",
            "btnText": "Save / Share",
            "inBounds": True,
            "overflow": 0,
            "btnClickableAboveModal": True,
        })
        net_before_tap = len(self.cdp.network_requests)
        await self.click(".toast-download-ready .toast-action-btn", touch=True)
        await self.wait("window.__pwaMock.shares.length === 2 && !q('.toast-download-ready')")
        self.assertFalse(
            any(image["id"] in url for _, url in self.cdp.network_requests[net_before_tap:]),
            "One-tap Save/Share must reuse in-memory File without re-fetching",
        )
        share1 = await self.cdp.eval_js("window.__pwaMock.shares[1]")
        self.assertEqual(share1["name"], "designer_spec_sheet.png")
        self.assertEqual(share1["type"], "image/png")
        self.assertEqual(base64.b64decode(share1["bytesB64"]), image_data)

        # 3. AbortError (user canceled Share Sheet) is silently ignored with zero toasts or fallback opens.
        await self.cdp.eval_js("window.__pwaMock.nextError = 'AbortError'")
        await self.click("#img-modal-download", touch=True)
        await self.wait("window.__pwaMock.aborts === 1 && !q('#img-modal-download.is-downloading')")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#toast-container').childElementCount"), 0)
        self.assertEqual(await self.cdp.eval_js("window.__pwaMock.opens.length"), 0)
        await self.click("#modal-image .modal-close", touch=True)

        # 4. Message attachment file chip download.
        await self.click(".msg-att-file .download-btn", touch=True)
        await self.wait("window.__pwaMock.shares.length === 3")
        share2 = await self.cdp.eval_js("window.__pwaMock.shares[2]")
        self.assertEqual(share2["name"], "spec-notes.txt")
        self.assertEqual(share2["type"], "text/plain")
        self.assertEqual(base64.b64decode(share2["bytesB64"]), file_data)

        # 5. Workspace file preview modal download (#fp-download).
        await self.click(".role-assistant .file-ref-link", touch=True)
        await self.visible("#fp-download")
        await self.click("#fp-download", touch=True)
        await self.wait("window.__pwaMock.shares.length === 4")
        share3 = await self.cdp.eval_js("window.__pwaMock.shares[3]")
        self.assertEqual(share3["name"], "design-preview.bin")
        self.assertEqual(share3["type"], "application/octet-stream")
        self.assertEqual(base64.b64decode(share3["bytesB64"]), binary_data)
        await self.click("#modal-file-preview .modal-close", touch=True)

        # 6. Thread Markdown export (#btn-export-md, filename from Content-Disposition).
        await self.click("#btn-header-more", touch=True)
        await self.visible("#btn-export-md")
        await self.click("#btn-export-md", touch=True)
        await self.wait("window.__pwaMock.shares.length === 5 && !q('#header-actions-menu.open')")
        share4 = await self.cdp.eval_js("window.__pwaMock.shares[4]")
        self.assertTrue(share4["name"].endswith(".md"), share4["name"])
        self.assertEqual(share4["type"], "text/markdown")
        exported_md = base64.b64decode(share4["bytesB64"]).decode("utf-8")
        self.assertIn("Download these iOS PWA files", exported_md)

        # 7. Project Library download + SFSafariViewController fallback when navigator.canShare is unavailable.
        await self.open_phone_sidebar()
        await self.open_project_page_popup(touch=True)
        await self.click("#pp-tab-btn-library", touch=True)
        await self.visible("#library-list .download-btn")
        await self.click("#library-list .download-btn", touch=True)
        await self.wait("window.__pwaMock.shares.length === 6")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#modal-library').checkVisibility()"))
        share5 = await self.cdp.eval_js("window.__pwaMock.shares[5]")
        self.assertEqual(share5["name"], "library-sheet.png")
        self.assertEqual(share5["type"], "image/png")
        self.assertEqual(base64.b64decode(share5["bytesB64"]), library_data)

        await self.cdp.eval_js("Object.defineProperty(navigator, 'canShare', { value: undefined, configurable: true })")
        await self.click("#library-list .download-btn", touch=True)
        await self.wait("window.__pwaMock.opens.length === 1")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#modal-library').checkVisibility()"))
        opens = await self.cdp.eval_js("window.__pwaMock.opens")
        expected_library_url = self.base + project_path + "/library/" + library["id"] + "/download"
        self.assertEqual(opens, [[expected_library_url, "_blank", "noopener,noreferrer"]])
        await self.close_project_page_popup(touch=True)

        # 8. Confirm the PWA top-level frame NEVER navigated away.
        nav_state = await self.cdp.eval_js("({ href: location.href, beforeUnloadCount: window.__pwaMock.beforeUnloadCount })")
        self.assertEqual(nav_state, {"href": initial_href, "beforeUnloadCount": 0})
        self.assertFalse(
            any(req_type == "Document" for req_type, _ in self.cdp.network_requests[after_load:]),
            f"Unexpected top-level Document navigation: {self.cdp.network_requests[after_load:]}",
        )

    async def stage_composer_files(self, files):
        root = await self.cdp.send("DOM.getDocument")
        node = await self.cdp.send("DOM.querySelector", {
            "nodeId": root["root"]["nodeId"], "selector": "#composer-file-input",
        })
        await self.cdp.send("DOM.setFileInputFiles", {
            "nodeId": node["nodeId"], "files": [str(file) for file in files],
        })

    async def stage_composer_image(self):
        file = self.root / "portrait.png"
        file.write_bytes(solid_png(250, 500))
        await self.stage_composer_files([file])
        await self.wait("q('.composer-attachments img')?.naturalWidth && !q('#btn-send').disabled")

    def attachment_layout_files(self):
        images = []
        for i in range(4):
            file = self.root / f"Attachment layout photo number {i + 1}.png"
            file.write_bytes(solid_png(240, 220 + 60 * i))
            images.append(file)
        notes = self.root / "Attachment layout notes with a long filename.txt"
        notes.write_text("Notes for the image attachments.\n")
        return images, notes

    async def test_mobile_composer_attachments_fit_and_swipe_horizontally(self):
        await self.check_staged_attachment_layout(390, 844, mobile=True)

    async def test_mobile_keyboard_composer_attachments_fit_one_row(self):
        await self.check_staged_attachment_layout(390, 844, mobile=True, keyboard=True)

    async def test_desktop_composer_attachments_fit_one_row(self):
        await self.check_staged_attachment_layout(1440, 900)

    async def check_staged_attachment_layout(self, width, height, *, mobile=False, keyboard=False):
        tid = self.new_project("Staged attachment layout")["coordinator"]["id"]
        await self.open(width, height, mobile=mobile, thread=tid)
        if keyboard:
            self.set_reply("The existing turn finished.", hold=True)
            await self.fill("#composer-input", "Keep the existing turn running")
            await self.click("#btn-send", touch=True)
            await self.wait("q('.msg-wrap.is-streaming') && q('#btn-stop')?.checkVisibility()")
            self.api(f"/api/threads/{tid}/messages", "POST", {"content": "A queued note", "mode": "queue"})
            await self.wait("q('.queue-item')?.checkVisibility()")
        images, notes = self.attachment_layout_files()
        files = [*images, notes]
        await self.stage_composer_files(files)
        await self.wait("document.querySelectorAll('.composer-attachments .att-chip').length === 5 && "
                        "!q('#btn-send').disabled && "
                        "[...document.querySelectorAll('.composer-attachments img')].every(img => img.naturalWidth)")
        if keyboard:
            await self.fill("#composer-input", "First line\nSecond line\nThird line")
            await self.cdp.send("Emulation.setSafeAreaInsetsOverride", {"insets": {"bottom": 34}})
            await self.cdp.eval_js("""
                Object.defineProperty(visualViewport, 'height', {configurable: true, value: 430});
                visualViewport.dispatchEvent(new Event('resize'));
            """)
            await self.wait("q('#app').clientHeight === 430")
        layout = await self.cdp.eval_js("""(() => {
            const rail = document.querySelector('.composer-attachments');
            const box = document.querySelector('#composer-box').getBoundingClientRect();
            const row = rail.getBoundingClientRect();
            const chips = [...rail.children].map(el => el.getBoundingClientRect());
            return {
                visible: row.top >= box.top && row.bottom <= box.bottom + 1 &&
                    chips.every(rect => rect.top >= row.top && rect.bottom <= row.bottom + 1),
                height: row.height,
                actionsFit: document.querySelector('.composer-bar').getBoundingClientRect().bottom <= box.bottom + 1,
                centerSpread: Math.max(...chips.map(r => r.top + r.height / 2)) -
                    Math.min(...chips.map(r => r.top + r.height / 2)),
                imageSizes: [...rail.querySelectorAll('img')].map(img => {
                    const r = img.getBoundingClientRect();
                    return [r.width, r.height, getComputedStyle(img).objectFit];
                }),
                fileSize: [chips.at(-1).width, chips.at(-1).height],
                overflow: document.documentElement.scrollWidth - innerWidth,
                scrollable: rail.scrollWidth > rail.clientWidth,
            };
        })()""")
        self.assertLessEqual(layout["centerSpread"], 1, layout)
        self.assertTrue(layout["visible"], layout)
        self.assertTrue(layout["actionsFit"], layout)
        self.assertLessEqual(layout["height"], 72, layout)
        self.assertEqual(layout["imageSizes"], [[52, 52, "cover"]] * 4, layout)
        self.assertLessEqual(layout["fileSize"][0], 190, layout)
        self.assertEqual(layout["fileSize"][1], 40, layout)
        self.assertEqual(layout["overflow"], 0, layout)
        if mobile:
            self.assertTrue(layout["scrollable"], layout)

        rail = "#composer-attachments"
        if mobile and not keyboard:
            extra = self.root / "Fifth attachment layout photo.png"
            extra.write_bytes(solid_png(240, 350))
            files.append(extra)
            await self.stage_composer_files([extra])
            await self.wait(f"q('{rail}').childElementCount === 6 && !q('#btn-send').disabled && "
                            f"q('{rail}').lastElementChild.querySelector('img')?.naturalWidth")
            point = await self.cdp.wait_for(f"""(() => {{
                const rail = document.querySelector('{rail}');
                const row = rail.getBoundingClientRect();
                const x = Math.floor(row.right - 30), y = Math.floor(row.top + 36);
                return rail.contains(document.elementFromPoint(x, y)) && [x, y];
            }})()""")
            x, y = point
            await self.swipe((x, y), (x - 65, y), (x - 132, y))
            await self.wait(f"location.hash === '#thread/{tid}' && q('{rail}').scrollLeft > 0 && "
                            "!q('#sidebar-backdrop').checkVisibility()")

        for i, file in enumerate(reversed(files)):
            selector = f"{rail} .att-chip[title^={json.dumps(file.name)}] button"
            metadata = await self.cdp.eval_js(f"""(() => {{
                const button = document.querySelector({json.dumps(selector)});
                return {{label: button.getAttribute('aria-label'), svg: !!button.querySelector('svg')}};
            }})()""")
            self.assertIn(file.name, metadata["label"])
            self.assertTrue(metadata["svg"])
            await self.click(selector, touch=mobile)
            await self.wait(f"q('{rail}').childElementCount === {len(files) - i - 1} && "
                            f"!q({json.dumps(selector)})")
        if keyboard:
            (self.root / "release").touch()

    async def test_mobile_sent_multi_image_gallery_preserves_preview_and_svg_download(self):
        tid = self.new_project("Sent image gallery")["coordinator"]["id"]
        await self.open(390, 844, mobile=True, thread=tid)
        images, _ = self.attachment_layout_files()
        await self.stage_composer_files(images[:3])
        await self.wait("q('#composer-attachments').childElementCount === 3 && !q('#btn-send').disabled")
        await self.fill("#composer-input", "Three photos")
        async with self.websocket() as ws:
            await self.click("#btn-send", touch=True)
            await self.event(ws, "message.done", lambda d: d["thread_id"] == tid)
        await self.wait("document.querySelectorAll('.role-user .msg-att-image').length === 3 && "
                        "[...document.querySelectorAll('.role-user .msg-att-img-btn img')].every(img => img.naturalWidth)")

        layout = await self.cdp.eval_js("""(() => {
            const tiles = [...document.querySelectorAll('.role-user .msg-att-image')];
            const rects = tiles.map(tile => tile.getBoundingClientRect());
            return {
                tops: rects.map(r => r.top),
                widths: rects.map(r => r.width),
                beside: rects.every((r, i) => !i || r.left >= rects[i - 1].right),
                inside: rects.every(r => r.left >= 0 && r.right <= innerWidth),
                svg: tiles.every(tile => tile.querySelector('.download-btn > svg')),
                overflow: document.documentElement.scrollWidth - innerWidth,
            };
        })()""")
        self.assertLessEqual(max(layout["tops"]) - min(layout["tops"]), 1, layout)
        self.assertTrue(all(104 <= w <= 116 for w in layout["widths"]), layout)
        self.assertTrue(layout["beside"] and layout["inside"] and layout["svg"], layout)
        self.assertEqual(layout["overflow"], 0, layout)

        async def check_image(index):
            await self.wait(f"""(() => {{
                const btn = document.querySelectorAll('.role-user .msg-att-img-btn')[{index}];
                const image = q('#img-modal-preview');
                const download = q('#img-modal-download');
                return q('#img-modal-counter').checkVisibility() &&
                    q('#img-modal-counter').textContent === '{index + 1} / 3' &&
                    image.getAttribute('src') === btn.dataset.imgUrl && image.naturalWidth &&
                    image.alt === btn.dataset.imgTitle && q('#img-modal-title').textContent === image.alt &&
                    download.getAttribute('href') === btn.dataset.imgDl && download.download === image.alt &&
                    q('#img-modal-prev').disabled === ({index} === 0) &&
                    q('#img-modal-next').disabled === ({index} === 2) &&
                    q('#img-modal-stage').dataset.zoomMode === 'fit';
            }})()""")

        await self.click(".role-user .msg-att-img-btn", touch=True)
        await check_image(0)
        await self.click("#img-modal-next", touch=True)
        await check_image(1)
        await self.click("#img-modal-prev", touch=True)
        await check_image(0)
        await self.press("1", 49)
        await self.wait("q('#img-modal-stage').dataset.zoomMode === 'zoom'")
        await self.press("ArrowRight", 39)
        await check_image(1)
        await self.press("ArrowLeft", 37)
        await check_image(0)
        x, y = await self.point_inside("#img-modal-preview")
        await self.swipe((x + 70, y), (x, y), (x - 70, y))
        await check_image(1)
        await self.press("ArrowRight", 39)
        await check_image(2)
        await self.press("ArrowRight", 39)
        await check_image(2)
        await self.click("#modal-image .modal-close", touch=True)
        await self.wait("document.activeElement === document.querySelectorAll('.role-user .msg-att-img-btn')[2]")

        preview = ".role-user .msg-att-image:nth-child(2) .msg-att-img-btn"
        await self.click(preview, touch=True)
        await self.wait(f"q('#modal-image').checkVisibility() && "
                        f"q('#img-modal-title').textContent === {json.dumps(images[1].name)}")
        await self.click("#modal-image .modal-close", touch=True)
        destination = Path(tempfile.mkdtemp(dir=self.root))
        await self.cdp.send("Browser.setDownloadBehavior", {"behavior": "allow", "downloadPath": str(destination)})
        await self.click(".role-user .msg-att-image:nth-child(2) .download-btn", touch=True)
        saved = destination / images[1].name
        await self.wait_for_path(self.server, saved.is_file)
        self.assertEqual(saved.read_bytes(), images[1].read_bytes())

    async def test_mobile_composer_with_keyboard_fits_attachment_text_and_actions(self):
        await self.check_mobile_keyboard_composer(844)

    async def test_short_mobile_viewport_fits_attachment_text_and_actions(self):
        await self.check_mobile_keyboard_composer(430)

    async def check_mobile_keyboard_composer(self, viewport_height):
        tid = self.new_project("Compact composer")["coordinator"]["id"]
        await self.open(390, viewport_height, mobile=True, thread=tid)
        await self.cdp.send("Emulation.setSafeAreaInsetsOverride", {"insets": {"bottom": 34}})
        self.set_reply("The fixture is finished.", hold=True)
        await self.fill("#composer-input", "Keep this turn running")
        await self.click("#btn-send", touch=True)
        await self.wait("q('.msg-wrap.is-streaming') && q('#btn-stop')?.checkVisibility()")
        await self.stage_composer_image()
        self.api(f"/api/threads/{tid}/messages", "POST", {"content": "A queued message", "mode": "queue"})
        await self.wait("q('#composer-queue .queue-item')?.checkVisibility()")
        await self.fill("#composer-input", "First line\nSecond line\nThird line")
        if viewport_height > 430:
            await self.cdp.eval_js("""
                Object.defineProperty(visualViewport, 'height', {configurable: true, value: 430});
                visualViewport.dispatchEvent(new Event('resize'));
            """)
        await self.wait("q('#app').clientHeight === 430")
        metrics = await self.cdp.eval_js("""(() => {
            const q = s => document.querySelector(s);
            const rect = s => q(s).getBoundingClientRect();
            const box = rect('#composer-box');
            const wrap = rect('#composer-wrap');
            const viewport = visualViewport.height + visualViewport.offsetTop;
            const input = q('#composer-input');
            input.scrollTop = 0;
            const inputStyle = getComputedStyle(input);
            const queue = q('#composer-queue');
            queue.scrollTop = queue.scrollHeight;
            const edit = q('#composer-queue [data-queue-edit]');
            const editRect = edit.getBoundingClientRect();
            const queueRect = queue.getBoundingClientRect();
            const areas = ['#composer-attachments', '#composer-queue', '#composer-input', '.composer-bar'];
            return {
                rectangles: [box.top, box.bottom, ...areas.map(s => [rect(s).top, rect(s).bottom])],
                inside: areas.map(s => rect(s).top >= box.top && rect(s).bottom <= box.bottom + 1),
                footerVisible: rect('.composer-bar').bottom <= viewport + 1,
                thumbnailFits: rect('.composer-attachments img').top >= rect('#composer-attachments').top &&
                    rect('.composer-attachments img').bottom <= rect('#composer-attachments').bottom + 1,
                queueActionFits: editRect.top >= queueRect.top && editRect.bottom <= queueRect.bottom + 1 &&
                    edit.contains(document.elementFromPoint(editRect.left + editRect.width / 2,
                        editRect.top + editRect.height / 2)),
                firstLineFits: input.clientHeight >= Math.floor(parseFloat(inputStyle.lineHeight) +
                    parseFloat(inputStyle.paddingTop) + parseFloat(inputStyle.paddingBottom)),
                firstLineHit: document.elementFromPoint(rect('#composer-input').left + 8,
                    rect('#composer-input').top + 10) === input,
                coverGap: viewport - box.bottom,
                wrapBottomGap: viewport - wrap.bottom,
                scrollable: input.scrollHeight <= input.clientHeight + 1 || inputStyle.overflowY === 'auto',
            };
        })()""")
        self.assertEqual(metrics["inside"], [True, True, True, True], metrics)
        self.assertTrue(metrics["footerVisible"] and metrics["thumbnailFits"], metrics)
        self.assertTrue(metrics["queueActionFits"], metrics)
        self.assertTrue(metrics["firstLineFits"] and metrics["firstLineHit"], metrics)
        self.assertTrue(metrics["scrollable"], metrics)
        self.assertAlmostEqual(metrics["coverGap"], 8 if viewport_height > 430 else 34, delta=1, msg=str(metrics))
        self.assertAlmostEqual(metrics["wrapBottomGap"], 0, delta=1, msg=str(metrics))
        if viewport_height > 430:
            await self.fill("#composer-input", "/")
            await self.wait("""(() => {
                const option = q('#composer-slash-menu .slash-menu-option');
                if (!option?.checkVisibility()) return false;
                const rect = option.getBoundingClientRect();
                return rect.top >= visualViewport.offsetTop && option.contains(document.elementFromPoint(
                    rect.left + rect.width / 2, rect.top + rect.height / 2));
            })()""")
            await self.cdp.eval_js("""
                delete visualViewport.height;
                visualViewport.dispatchEvent(new Event('resize'));
            """)
            await self.wait("q('#app').clientHeight === 844 && "
                            "getComputedStyle(q('#composer-wrap')).paddingBottom === '34px'")
        (self.root / "release").touch()

    async def test_desktop_tall_composer_keeps_attachment_and_footer_visible(self):
        tid = self.new_project("Tall desktop draft")["coordinator"]["id"]
        await self.open(1440, 900, thread=tid)
        await self.stage_composer_image()
        await self.fill("#composer-input", "\n".join(f"Draft line {i}" for i in range(40)))
        await self.wait("""(() => {
            const input = q('#composer-input');
            return input.scrollHeight > input.clientHeight && getComputedStyle(input).overflowY === 'auto';
        })()""")
        metrics = await self.cdp.eval_js("""(() => {
            const rect = s => document.querySelector(s).getBoundingClientRect();
            const box = rect('#composer-box');
            return ['#composer-attachments', '#composer-input', '.composer-bar'].map(s =>
                rect(s).top >= box.top && rect(s).bottom <= box.bottom + 1);
        })()""")
        self.assertEqual(metrics, [True, True, True])

    async def test_mobile_attachment_follows_after_delayed_image_layout(self):
        tid = await self.open_long_read_conversation(390, 844, mobile=True)
        await self.stage_composer_image()
        await self.cdp.eval_js("""
            // Give the loaded image a smaller provisional size, then let the
            // transcript reflow in a later frame without another load event.
            const style = document.createElement('style');
            style.id = 'provisional-attachment-size';
            style.textContent = '.msg-att-img-btn img {max-height: 16px}';
            document.head.append(style);
        """)
        self.set_reply("A short reply.", hold=True)
        await self.fill("#composer-input", "Sending a photo.\nPlease check it.")
        await self.click("#btn-send", touch=True)
        await self.wait("q('.role-user .msg-att-img-btn img')?.naturalHeight === 500 && "
                        "q('.msg-wrap.is-streaming') && val('#composer-input') === ''")
        await self.wait("""(() => {
            const box = q('#messages-container');
            return box.scrollHeight - box.clientHeight - box.scrollTop <= 1;
        })()""")
        before = await self.cdp.eval_js("document.querySelector('#messages-container').scrollHeight")
        await self.cdp.eval_js("document.getElementById('provisional-attachment-size').remove()")
        await self.wait(f"q('#messages-container').scrollHeight > {before} + 100")
        await self.assert_sent_bubble_at_bottom()

        # The same reflow leaves a reader in history once they deliberately scroll up.
        await self.wheel_up_in_chat()
        position, height = await self.cdp.eval_js("""(() => {
            const box = document.querySelector('#messages-container');
            return [box.scrollTop, box.scrollHeight];
        })()""")
        await self.cdp.eval_js("document.querySelector('.role-user .msg-att-img-btn img').style.maxHeight = '240px'")
        await self.wait(f"q('#messages-container').scrollHeight > {height} + 50")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('#messages-container').scrollTop"), position)
        await self.click("#btn-scroll-bottom", touch=True)
        await self.wait("""(() => {
            const box = q('#messages-container');
            return box.scrollHeight - box.clientHeight - box.scrollTop <= 1;
        })()""")
        async with self.websocket() as ws:
            (self.root / "release").touch()
            await self.event(ws, "message.done", lambda d: d["thread_id"] == tid)
        await self.wait("q('.role-assistant:last-child .msg-bubble')?.textContent === 'A short reply.'")
        await self.assert_sent_bubble_at_bottom()

    async def test_ipad_keyboard_layout_during_live_turn(self):
        await self.verify_keyboard_layout(820, 1180, top=260, keyboard_height=620)

    async def test_mobile_keyboard_layout_during_live_turn(self):
        await self.verify_keyboard_layout(390, 844, top=0, keyboard_height=480)

    async def verify_keyboard_layout(self, width, height, *, top, keyboard_height):
        project = self.new_project("Viewport")
        tid = project["coordinator"]["id"]
        await self.open(width, height, mobile=True, thread=tid)
        self.set_reply(f"Finished at {width}px.", hold=True)
        await self.fill("#composer-input", f"Run at {width}px")
        await self.click("#btn-send")
        await self.wait("q('.msg-wrap.is-streaming .msg-bubble')?.textContent === 'Live fixture is streaming.' && q('#btn-stop:not(.hidden)')")
        # Both cases exercise a real CLI turn under the configured launcher.
        group_records = list((self.data / "turns").glob("*/agent-group"))
        self.assertEqual(len(group_records), int(os.environ.get("TERRACE_TEST_DETACHED_TURNS", "").strip() == "1"))
        await self.cdp.eval_js(f"""(() => {{
            Object.defineProperty(visualViewport, 'offsetTop', {{configurable: true, value: {top}}});
            Object.defineProperty(visualViewport, 'height', {{configurable: true, value: {keyboard_height}}});
            visualViewport.dispatchEvent(new Event('resize'));
            visualViewport.dispatchEvent(new Event('scroll'));
        }})()""")
        await self.wait(f"q('#app').clientHeight === {keyboard_height}")
        metrics = await self.cdp.eval_js("""(() => {
            const q = s => document.querySelector(s);
            const rect = s => q(s).getBoundingClientRect();
            const app = rect('#app'), header = rect('.chat-header');
            const box = rect('#composer-box'), input = rect('#composer-input'), bar = rect('.composer-bar');
            const sel = rect('.composer-selectors'), btns = rect('.composer-buttons');
            const stop = rect('#btn-stop');
            const boxStyle = getComputedStyle(q('#composer-box'));
            const barStyle = getComputedStyle(q('.composer-bar'));
            const top = visualViewport.offsetTop;
            const bottom = top + visualViewport.height;
            const writingHeight = input.height + parseFloat(boxStyle.paddingTop || '0');
            return {
                viewport: [innerWidth, innerHeight],
                keyboardGap: bottom - app.bottom,
                composerVisible: bar.top >= top && bar.bottom <= bottom,
                headerVisible: header.height > 0 && header.top >= top && header.bottom <= bottom,
                overflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
                boxHeight: +box.height.toFixed(1),
                inputHeight: +input.height.toFixed(1),
                writingShare: +(writingHeight / box.height).toFixed(3),
                barBorderTop: barStyle.borderTopWidth,
                singleRowBar: sel.top < btns.bottom && sel.bottom > btns.top && sel.right <= btns.left + 1,
                stopVisible: Boolean(q('#btn-stop')?.checkVisibility()),
                sendVisible: Boolean(q('#btn-send')?.checkVisibility()),
                stopSquare: Math.abs(stop.width - stop.height) <= 1 && stop.width >= 31 && stop.width <= 35,
            };
        })()""")
        self.assertEqual(metrics["viewport"], [width, height])
        self.assertEqual(metrics["keyboardGap"], 0, metrics)
        self.assertTrue(metrics["composerVisible"], metrics)
        self.assertTrue(metrics["headerVisible"], metrics)
        self.assertEqual(metrics["overflow"], 0, metrics)
        self.assertEqual(metrics["barBorderTop"], "0px", metrics)
        self.assertTrue(metrics["singleRowBar"], metrics)
        self.assertTrue(metrics["stopVisible"] and not metrics["sendVisible"], metrics)
        self.assertTrue(metrics["stopSquare"], metrics)
        self.assertLessEqual(metrics["boxHeight"], 98, metrics)
        self.assertGreaterEqual(metrics["writingShare"], 0.47, metrics)

        # Typing while running reveals #btn-send beside #btn-stop on the same single row without overflow.
        await self.fill("#composer-input", "Live steer check")
        typing = await self.cdp.eval_js("""(() => {
            const q = s => document.querySelector(s);
            const rect = s => q(s).getBoundingClientRect();
            const sel = rect('.composer-selectors'), btns = rect('.composer-buttons');
            const stop = rect('#btn-stop'), send = rect('#btn-send');
            return {
                stopVisible: Boolean(q('#btn-stop')?.checkVisibility()),
                sendVisible: Boolean(q('#btn-send')?.checkVisibility()),
                sendReady: q('#btn-send').classList.contains('is-ready'),
                sameRow: sel.top < btns.bottom && sel.bottom > btns.top && sel.right <= btns.left + 1 &&
                    stop.top < send.bottom && stop.bottom > send.top && stop.right < send.left,
                overflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
            };
        })()""")
        self.assertTrue(typing["stopVisible"] and typing["sendVisible"] and typing["sendReady"], typing)
        self.assertTrue(typing["sameRow"], typing)
        self.assertEqual(typing["overflow"], 0, typing)
        await self.fill("#composer-input", "")
        await self.wait("q('#btn-stop')?.checkVisibility() && !q('#btn-send')?.checkVisibility()")
        await self.cdp.eval_js("""(() => {
            delete visualViewport.offsetTop;
            delete visualViewport.height;
            visualViewport.dispatchEvent(new Event('resize'));
        })()""")
        await self.wait(f"q('#app').clientHeight === {height}")
        (self.root / "release").touch()
        await self.wait(
            f"q('.role-assistant:last-child .msg-bubble')?.textContent === 'Finished at {width}px.' "
            "&& q('#btn-stop.hidden')"
        )

    async def test_inline_artifact_polish_desktop_and_mobile(self):
        project = self.new_project("inline-polish")
        pid = project["project"]["id"]
        cid = project["coordinator"]["id"]
        workspace = Path(project["project"]["workspace_path"])
        docs_dir = workspace / "docs"
        docs_dir.mkdir()
        summary = workspace / "summary.md"
        summary.write_text(
            "---\ntitle: Release Summary\n---\n\n# Release Summary\n\n"
            "All 42 checks passed cleanly.\nLatency fell by 31% across workers.\n"
            "Next milestone ready for rollout.\n",
            encoding="utf-8",
        )
        arch = docs_dir / "architecture.markdown"
        arch.write_text("# Architecture Notes\n\nModular layout with zero regressions.\n", encoding="utf-8")
        notes = workspace / "notes.md"
        notes.write_text("# Field Notes\n\nQuick checklist verified.\n", encoding="utf-8")
        overflow = workspace / "overflow.md"
        overflow.write_text("# Fourth Doc\n\nCapped beyond three cards.\n", encoding="utf-8")
        code_go = workspace / "main.go"
        code_go.write_text("package main\n", encoding="utf-8")
        backup_bak = workspace / "projects.db.bak"
        backup_bak.write_text("backup bytes\n", encoding="utf-8")
        config_json = workspace / "config.json"
        config_json.write_text('{"ok": true}\n', encoding="utf-8")

        worker_id = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Polish worker", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]

        reply = (
            f"Completed [Polish worker](thread://{worker_id}) and exported reports:\n\n"
            f"- Primary report: [summary.md](file://{summary}), duplicate [Summary]({summary}#L1-L4), "
            f"[architecture.markdown](./docs/architecture.markdown), [notes.md](./notes.md), "
            f"and [overflow.md](./overflow.md).\n"
            f"- Code & backups (should not spawn cards): [main.go](file://{code_go}), "
            f"[projects.db.bak](file://{backup_bak}), and [config.json](file://{config_json}).\n\n"
            "| Metric | Before | After |\n"
            "| --- | --- | --- |\n"
            "| Checks | 38/38 | 42/42 |\n"
            "| Latency | 420ms | 288ms |\n"
        )
        self.set_reply(reply)
        async with self.websocket() as ws:
            self.api(f"/api/threads/{cid}/messages", "POST", {"content": "Show inline polish"})
            await self.event(ws, "message.done", lambda d: d["thread_id"] == cid)

        await self.cdp.send("Emulation.setEmulatedMedia", {
            "features": [{"name": "prefers-color-scheme", "value": "light"}],
        })
        await self.open(1440, 900, mobile=False, thread=cid)
        await self.wait(
            "document.querySelectorAll('.role-assistant .md-doc-card[data-state=\"ready\"]').length === 3"
        )

        # Verify card count (max 3, deduplicated, non-.md excluded), real snippet, fixed size, and zero re-fetch cache.
        cards_info = await self.cdp.eval_js("""(() => {
            const cards = [...document.querySelectorAll('.role-assistant .md-doc-card')];
            return cards.map(card => {
                const rect = card.getBoundingClientRect();
                return {
                    name: card.querySelector('.md-doc-card-name').textContent.trim(),
                    badge: card.querySelector('.md-doc-card-badge').textContent.trim(),
                    heading: card.querySelector('.md-doc-card-heading').textContent.trim(),
                    excerpt: card.querySelector('.md-doc-card-excerpt').textContent.trim(),
                    state: card.dataset.state,
                    width: Math.round(rect.width),
                    height: Math.round(rect.height),
                };
            });
        })()""")
        self.assertEqual([c["name"] for c in cards_info], ["summary.md", "architecture.markdown", "notes.md"], cards_info)
        self.assertTrue(all(c["badge"] == "MD" and c["state"] == "ready" for c in cards_info), cards_info)
        self.assertEqual(cards_info[0]["heading"], "Release Summary", cards_info)
        self.assertIn("All 42 checks passed cleanly.", cards_info[0]["excerpt"], cards_info)
        self.assertIn("Modular layout with zero regressions.", cards_info[1]["excerpt"], cards_info)
        for c in cards_info:
            self.assertEqual((c["width"], c["height"]), (148, 132), c)

        # Cache check: switching language via UI button triggers full message re-render with 0 extra /files/raw fetches.
        await self.cdp.eval_js("""(() => {
            const origFetch = window.fetch.bind(window);
            window.__rawFetchCount = 0;
            window.fetch = async (url, opts) => {
                if (String(url).includes('/files/raw')) window.__rawFetchCount++;
                return origFetch(url, opts);
            };
        })()""")
        await self.cdp.eval_js("document.querySelector('#btn-lang').click()")
        await self.wait("document.documentElement.lang === 'zh-CN'")
        await self.cdp.eval_js("document.querySelector('#btn-lang').click()")
        await self.wait("document.documentElement.lang === 'en'")
        await self.wait(
            "document.querySelectorAll('.role-assistant .md-doc-card[data-state=\"ready\"]').length === 3"
        )
        self.assertEqual(await self.cdp.eval_js("window.__rawFetchCount"), 0)

        # Clicking the summary.md card opens the existing File Preview modal with real file content.
        await self.click(".md-doc-card")
        await self.wait(
            "!q('#modal-file-preview.hidden') && q('#fp-title').textContent.includes('summary.md')"
            " && q('#fp-body').textContent.includes('All 42 checks passed cleanly.')"
        )
        await self.click("#modal-file-preview .modal-close")
        await self.wait("Boolean(q('#modal-file-preview.hidden'))")

        # Trigger a real driver auth failure (status === "error") and verify structured alert card.
        self.set_error("Authentication failed: token expired. Please sign in again.")
        async with self.websocket() as ws:
            self.api(f"/api/threads/{cid}/messages", "POST", {"content": "Trigger auth failure"})
            await self.event(ws, "message.done", lambda d: d["thread_id"] == cid)

        await self.wait(
            "q('.system-alert-card[data-alert-kind=\"auth\"][role=\"alert\"]')?.checkVisibility()"
        )

        # Verify ZH localization of the structured alert card via language toggle, then restore EN.
        await self.cdp.eval_js("document.querySelector('#btn-lang').click()")
        await self.wait("q('.system-alert-title')?.textContent.trim() === '需要重新认证'")
        await self.cdp.eval_js("document.querySelector('#btn-lang').click()")
        await self.wait("q('.system-alert-title')?.textContent.trim() === 'Authentication required'")

        # Inspect de-pill'd thread link, hairline table, doc cards, and alert card across desktop + mobile & light + dark.
        theme_colors = []
        for width, height in ((1440, 900), (390, 844)):
            mobile = width == 390
            await self.cdp.set_viewport(width, height, mobile=mobile)
            for theme in ("light", "dark"):
                if (await self.cdp.eval_js("document.documentElement.dataset.theme")) != theme:
                    await self.choose_theme(theme, via_js=True)
                    await self.wait(f"document.documentElement.dataset.theme === '{theme}'")
                metrics = await self.cdp.eval_js("""(() => {
                    const bubble = document.querySelector('.role-assistant .md-body');
                    const link = bubble.querySelector('.thread-ref-link');
                    const label = link.querySelector('.thread-ref-label');
                    const linkStyle = getComputedStyle(link);
                    const range = document.createRange();
                    range.selectNodeContents(label.firstChild);
                    const linkRects = [...range.getClientRects()];
                    const linkBox = link.getBoundingClientRect();
                    const parentBox = link.parentElement.getBoundingClientRect();

                    const tableWrap = bubble.querySelector('.md-table-wrap');
                    const wrapStyle = getComputedStyle(tableWrap);
                    const thStyle = getComputedStyle(bubble.querySelector('thead th'));
                    const tdStyle = getComputedStyle(bubble.querySelector('tbody td'));

                    const card = document.querySelector('.md-doc-card');
                    const cardStyle = getComputedStyle(card);
                    const alert = document.querySelector('.system-alert-card');
                    const alertStyle = getComputedStyle(alert);
                    return {
                        docOverflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
                        bubbleOverflow: bubble.scrollWidth - bubble.clientWidth,
                        tableOverflow: tableWrap.scrollWidth - tableWrap.clientWidth,
                        linkBorderWidth: linkStyle.borderTopWidth,
                        linkBorderStyle: linkStyle.borderTopStyle,
                        linkBg: linkStyle.backgroundColor,
                        linkLines: new Set(linkRects.map(r => Math.round(r.top))).size,
                        linkHeight: linkBox.height,
                        linkOverflow: Math.max(parentBox.left - linkBox.left, linkBox.right - parentBox.right),
                        tableWrapBorder: wrapStyle.borderTopWidth,
                        tableWrapBg: wrapStyle.backgroundColor,
                        thBg: thStyle.backgroundColor,
                        thBorderBottom: thStyle.borderBottomWidth,
                        tdBorderBottom: tdStyle.borderBottomWidth,
                        tdBorderLeft: tdStyle.borderLeftWidth,
                        tdBorderRight: tdStyle.borderRightWidth,
                        alertTitle: alert.querySelector('.system-alert-title').textContent.trim(),
                        alertDetail: alert.querySelector('.system-alert-detail').textContent.trim(),
                        alertHint: alert.querySelector('.system-alert-hint').textContent.trim(),
                        alertHasSvg: Boolean(alert.querySelector('svg.system-alert-icon')),
                        alertOverflow: alert.scrollWidth - alert.clientWidth,
                        alertBg: alertStyle.backgroundColor,
                        cardBg: cardStyle.backgroundColor,
                    };
                })()""")
                with self.subTest(viewport=(width, height), theme=theme):
                    self.assertEqual(metrics["docOverflow"], 0, metrics)
                    self.assertLessEqual(metrics["bubbleOverflow"], 1, metrics)
                    self.assertLessEqual(metrics["tableOverflow"], 1, metrics)
                    self.assertEqual((metrics["linkBorderWidth"], metrics["linkBorderStyle"]), ("0px", "none"), metrics)
                    self.assertEqual(metrics["linkBg"], "rgba(0, 0, 0, 0)", metrics)
                    self.assertEqual(metrics["linkLines"], 1, metrics)
                    self.assertLessEqual(metrics["linkHeight"], 32, metrics)
                    self.assertLessEqual(metrics["linkOverflow"], 0, metrics)
                    self.assertEqual((metrics["tableWrapBorder"], metrics["tableWrapBg"]), ("0px", "rgba(0, 0, 0, 0)"), metrics)
                    self.assertEqual((metrics["thBg"], metrics["thBorderBottom"]), ("rgba(0, 0, 0, 0)", "1px"), metrics)
                    self.assertEqual((metrics["tdBorderBottom"], metrics["tdBorderLeft"], metrics["tdBorderRight"]), ("1px", "0px", "0px"), metrics)
                    self.assertEqual(metrics["alertTitle"], "Authentication required", metrics)
                    self.assertIn("Authentication failed: token expired.", metrics["alertDetail"], metrics)
                    self.assertTrue(metrics["alertHint"], metrics)
                    self.assertTrue(metrics["alertHasSvg"], metrics)
                    self.assertLessEqual(metrics["alertOverflow"], 0, metrics)
                    await self.assert_swipe_layout(width, height)
                if width == 1440:
                    theme_colors.append((metrics["cardBg"], metrics["alertBg"]))
        self.assertEqual(len(set(theme_colors)), 2, f"Light and dark theme colors must differ: {theme_colors}")

    async def test_desktop_uploaded_video_attachments_preview_inline(self):
        await self.check_uploaded_video_attachments(1440, 900)

    async def test_mobile_uploaded_video_attachments_preview_inline(self):
        await self.check_uploaded_video_attachments(390, 844, mobile=True)

    async def check_uploaded_video_attachments(self, width, height, *, mobile=False):
        project = self.new_project("Video attachments")
        pid, tid = project["project"]["id"], project["coordinator"]["id"]
        await self.open(width, height, mobile=mobile, thread=tid)

        mp4_file = self.root / "demo-clip.mp4"
        mov_file = self.root / "screen-capture.mov"
        txt_file = self.root / "video-notes.txt"
        mp4_file.write_bytes(MP4)
        mov_file.write_bytes(MOV)
        txt_file.write_text("Attached alongside videos.\n")

        await self.stage_composer_files([mp4_file, mov_file, txt_file])
        await self.wait("document.querySelectorAll('.composer-attachments .att-chip').length === 3 && !q('#btn-send').disabled")

        staged = await self.cdp.eval_js("""(() => {
            const rail = document.querySelector('.composer-attachments');
            const videoChips = [...rail.querySelectorAll('.att-chip-video')];
            const genericChip = rail.querySelector('.att-chip-file:not(.att-chip-video)');
            return {
                videoCount: videoChips.length,
                videoIcons: videoChips.map(c => c.querySelector('svg.ico')?.innerHTML || ''),
                genericIcon: genericChip?.querySelector('svg.ico')?.innerHTML || '',
                overflow: document.documentElement.scrollWidth - innerWidth,
            };
        })()""")
        self.assertEqual(staged["videoCount"], 2, staged)
        self.assertTrue(all(staged["videoIcons"]), staged)
        self.assertTrue(staged["genericIcon"], staged)
        self.assertNotEqual(staged["videoIcons"][0], staged["genericIcon"], staged)
        self.assertEqual(staged["videoIcons"][0], staged["videoIcons"][1], staged)
        self.assertEqual(staged["overflow"], 0, staged)

        await self.fill("#composer-input", "Preview uploaded video attachments")
        async with self.websocket() as ws:
            await self.click("#btn-send", touch=mobile)
            await self.event(ws, "message.done", lambda d: d["thread_id"] == tid)

        await self.wait(
            "document.querySelectorAll('.role-user .msg-att-video video.msg-att-video-player').length === 2 && "
            "document.querySelectorAll('.role-user .msg-att-file').length === 1"
        )
        await self.wait(
            "[...document.querySelectorAll('.role-user .msg-att-video video.msg-att-video-player')]"
            ".every(v => v.readyState >= HTMLMediaElement.HAVE_METADATA && v.videoWidth > 0 && v.videoHeight > 0 && !v.error)"
        )

        rendered = await self.cdp.eval_js("""(() => {
            const cards = [...document.querySelectorAll('.role-user .msg-att-video')];
            return {
                cards: cards.map(card => {
                    const video = card.querySelector('video.msg-att-video-player');
                    const dl = card.querySelector('.msg-att-video-caption a.download-btn');
                    const rect = card.getBoundingClientRect();
                    const vRect = video.getBoundingClientRect();
                    return {
                        label: video.getAttribute('aria-label'),
                        controls: video.controls,
                        playsInline: video.playsInline,
                        preload: video.preload,
                        controlsList: video.getAttribute('controlslist'),
                        readyState: video.readyState,
                        videoWidth: video.videoWidth,
                        videoHeight: video.videoHeight,
                        srcPath: new URL(video.src).pathname,
                        dlHref: new URL(dl.href).pathname + new URL(dl.href).search,
                        dlDownload: dl.getAttribute('download'),
                        dlText: dl.textContent.trim(),
                        dlSvg: Boolean(dl.querySelector(':scope > svg')),
                        captionName: card.querySelector('.msg-att-video-caption .att-chip-name')?.textContent,
                        captionSize: card.querySelector('.msg-att-video-caption .att-chip-size')?.textContent,
                        cardLeft: rect.left,
                        cardRight: rect.right,
                        cardWidth: rect.width,
                        videoHeightPx: vRect.height,
                    };
                }),
                docOverflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
                msgOverflow: document.querySelector('#messages-container').scrollWidth - document.querySelector('#messages-container').clientWidth,
                fileChipHeight: document.querySelector('.role-user .msg-att-file')?.getBoundingClientRect().height || 0,
                innerWidth,
            };
        })()""")
        self.assertEqual(rendered["docOverflow"], 0, rendered)
        self.assertEqual(rendered["msgOverflow"], 0, rendered)
        self.assertTrue(0 < rendered["fileChipHeight"] <= 60, rendered)
        self.assertEqual([c["label"] for c in rendered["cards"]], ["demo-clip.mp4", "screen-capture.mov"], rendered)
        for card in rendered["cards"]:
            self.assertTrue(card["controls"] and card["playsInline"], card)
            self.assertEqual(card["preload"], "metadata", card)
            self.assertEqual(card["controlsList"], "nodownload", card)
            self.assertEqual((card["videoWidth"], card["videoHeight"]), (128, 96), card)
            self.assertTrue(card["srcPath"].startswith(f"/api/projects/{pid}/uploads/"), card)
            self.assertEqual(card["dlHref"], card["srcPath"] + "?download=1", card)
            self.assertEqual(card["dlDownload"], card["label"], card)
            self.assertEqual(card["dlText"], "", card)
            self.assertTrue(card["dlSvg"], card)
            self.assertEqual(card["captionName"], card["label"], card)
            self.assertTrue(card["captionSize"], card)
            self.assertGreaterEqual(card["cardLeft"], 0, card)
            self.assertLessEqual(card["cardRight"], rendered["innerWidth"] + 0.5, card)
            self.assertLessEqual(card["cardWidth"], 360.5, card)
            self.assertGreater(card["videoHeightPx"], 0, card)
            self.assertLessEqual(card["videoHeightPx"], 260.5, card)

        # Verify Range inline serving & ?download=1 attachment headers for both MP4 and MOV.
        responses = await self.cdp.eval_js("""(async () => {
            const out = [];
            for (const card of document.querySelectorAll('.role-user .msg-att-video')) {
                const video = card.querySelector('video.msg-att-video-player');
                const dl = card.querySelector('a.download-btn');
                const partial = await fetch(video.src, { headers: { Range: 'bytes=0-15' } });
                const full = await fetch(dl.href);
                out.push({
                    label: video.getAttribute('aria-label'),
                    status: partial.status,
                    range: partial.headers.get('Content-Range'),
                    acceptRanges: partial.headers.get('Accept-Ranges'),
                    contentType: partial.headers.get('Content-Type'),
                    nosniff: partial.headers.get('X-Content-Type-Options'),
                    inline: partial.headers.get('Content-Disposition')?.startsWith('inline;'),
                    headBytes: Array.from(new Uint8Array(await partial.arrayBuffer())),
                    dlStatus: full.status,
                    dlType: full.headers.get('Content-Type'),
                    dlAttachment: full.headers.get('Content-Disposition')?.startsWith('attachment;'),
                    dlBytes: Array.from(new Uint8Array(await full.arrayBuffer())),
                });
            }
            return out;
        })()""")
        expected = [
            ("demo-clip.mp4", "video/mp4", MP4),
            ("screen-capture.mov", "video/quicktime", MOV),
        ]
        for got, (label, mime, payload) in zip(responses, expected):
            self.assertEqual(got["label"], label)
            self.assertEqual(got["status"], 206, got)
            self.assertEqual(got["range"], f"bytes 0-15/{len(payload)}", got)
            self.assertEqual(got["acceptRanges"], "bytes", got)
            self.assertEqual(got["contentType"], mime, got)
            self.assertEqual(got["nosniff"], "nosniff", got)
            self.assertTrue(got["inline"], got)
            self.assertEqual(got["headBytes"], list(payload[:16]))
            self.assertEqual(got["dlStatus"], 200, got)
            self.assertEqual(got["dlType"], "application/octet-stream", got)
            self.assertTrue(got["dlAttachment"], got)
            self.assertEqual(got["dlBytes"], list(payload))

        # Verify clicking the icon-only SVG download button saves the original video bytes.
        destination = Path(tempfile.mkdtemp(dir=self.root))
        await self.cdp.send("Browser.setDownloadBehavior", {"behavior": "allow", "downloadPath": str(destination)})
        await self.click(".role-user .msg-att-video:nth-child(2) .download-btn", touch=mobile)
        saved = destination / mov_file.name
        await self.wait_for_path(self.server, saved.is_file)
        self.assertEqual(saved.read_bytes(), MOV)

    async def test_recording_micro_ux_desktop_and_mobile(self):
        project = self.new_project("Recording micro UX")
        pid = project["project"]["id"]
        cid = project["coordinator"]["id"]
        w1 = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Test alerts with the sample workload",
            "workspace_mode": "shared",
            "auto_start": False,
        })["thread"]["id"]
        w2 = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Audit telemetry schema",
            "workspace_mode": "shared",
            "auto_start": False,
        })["thread"]["id"]
        w3 = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Mentioned only worker",
            "workspace_mode": "shared",
            "auto_start": False,
        })["thread"]["id"]

        now = datetime.now(timezone.utc)
        t_long = (now - timedelta(minutes=6)).isoformat().replace("+00:00", "Z")
        t_ok = (now - timedelta(minutes=4, seconds=10)).isoformat().replace("+00:00", "Z")
        t_reply = (now - timedelta(minutes=3, seconds=10)).isoformat().replace("+00:00", "Z")
        t_report = (now - timedelta(minutes=2, seconds=10)).isoformat().replace("+00:00", "Z")
        t_resolve = (now - timedelta(minutes=1, seconds=40)).isoformat().replace("+00:00", "Z")
        t_mention = (now - timedelta(minutes=1, seconds=10)).isoformat().replace("+00:00", "Z")
        plan_json = json.dumps({
            "steps": [
                {"id": "s1", "title": "Inspect existing code and sample data", "status": "done"},
                {"id": "s2", "title": "Write evaluation plan and selection criteria", "status": "in_progress"},
                {"id": "s3", "title": "Run a small trial to verify alert behavior", "status": "pending"},
                {"id": "s4", "title": "Compile journal and short summary report", "status": "pending"},
            ],
            "updated_at": t_reply,
        })
        long_token = "RightAlignedCompactBubbleWrapCheck_" + ("X" * 90)
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.execute(
                "UPDATE threads SET status = ?, plan_json = ?, updated_at = ? WHERE id = ?",
                ("running", plan_json, t_reply, w1),
            )
            db.execute(
                "UPDATE threads SET status = ?, updated_at = ? WHERE id = ?",
                ("done", t_reply, w2),
            )
            db.execute(
                "UPDATE threads SET status = ?, updated_at = ? WHERE id = ?",
                ("done", t_reply, w3),
            )
            db.executemany(
                "INSERT INTO messages(id, thread_id, role, author_label, content, tool_calls_json, status, created_at) "
                "VALUES (?, ?, ?, ?, ?, ?, 'done', ?)",
                [
                    ("msg_u_long", cid, "user", "You", long_token, "[]", t_long),
                    ("msg_u_ok", cid, "user", "You", "ok", "[]", t_ok),
                    (
                        "msg_c_dispatch",
                        cid,
                        "assistant",
                        "claude:sonnet",
                        (
                            f"Starting on it: checking alert behavior on the sample workload "
                            f"via [Test alerts with the sample workload](thread://{w1}) and "
                            f"[Audit telemetry schema](thread://{w2}), while merely referencing "
                            f"[Mentioned only worker](thread://{w3})."
                        ),
                        json.dumps([
                            {
                                "name": "call_mcp_tool",
                                "status": "done",
                                "duration_seconds": 0.4,
                                "parameters": {
                                    "ToolName": "spawn_worker_thread",
                                    "Arguments": {"title": "Test alerts with the sample workload"},
                                },
                                "output": json.dumps({"thread_id": w1}),
                            },
                            {
                                "name": "call_mcp_tool",
                                "status": "done",
                                "duration_seconds": 0.2,
                                "parameters": {
                                    "ToolName": "message_worker_thread",
                                    "Arguments": {"thread_id": w2, "message": "Audit schema changes"},
                                },
                                "output": json.dumps({"ok": True, "thread_id": w2}),
                            },
                        ]),
                        t_reply,
                    ),
                    (
                        "msg_w2_report",
                        cid,
                        "worker_report",
                        "Worker",
                        (
                            f"[Worker Update] [Audit telemetry schema](thread://{w2})\n"
                            f"- Status: **done**\n"
                            f"- Summary:\nSchema audit complete and verified."
                        ),
                        "[]",
                        t_report,
                    ),
                    (
                        "msg_c_resolve",
                        cid,
                        "assistant",
                        "claude:sonnet",
                        f"[Audit telemetry schema](thread://{w2}) 已复核版本一致并 resolve，当前稳态运行中。",
                        json.dumps([{
                            "name": "call_mcp_tool",
                            "status": "done",
                            "duration_seconds": 0.2,
                            "parameters": {
                                "ToolName": "resolve_worker_thread",
                                "Arguments": {"thread_id": w2},
                            },
                            "output": json.dumps({"ok": True, "thread_id": w2, "status": "resolved"}),
                        }]),
                        t_resolve,
                    ),
                    (
                        "msg_c_mention",
                        cid,
                        "assistant",
                        "claude:sonnet",
                        f"Follow-up note referencing [Mentioned only worker](thread://{w3}) without dispatching.",
                        "[]",
                        t_mention,
                    ),
                ],
            )
        self.api(f"/api/threads/{cid}/read", "POST", {"message_id": "msg_c_mention"})

        await self.cdp.send("Emulation.setEmulatedMedia", {
            "features": [{"name": "prefers-color-scheme", "value": "dark"}],
        })
        await self.open(1440, 900, mobile=False, thread=cid)
        await self.wait(
            "q('[data-msg-id=msg_u_ok] .msg-bubble') && "
            "q('[data-msg-id=msg_c_dispatch] .coord-dispatch-rows') && "
            "q('[data-msg-id=msg_c_resolve] .activity-fold .work-trace-label')?.textContent.trim() === 'Work trace'"
        )

        # Move pointer to neutral area so no message is hovered at rest.
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": 10, "y": 10})
        await asyncio.sleep(0.22)

        resting = await self.cdp.eval_js(f"""(() => {{
            const okWrap = document.querySelector('[data-msg-id=msg_u_ok]');
            const okBubble = okWrap.querySelector(':scope > .msg-bubble');
            const okMeta = okWrap.querySelector(':scope > .msg-meta');
            const okFooter = okWrap.querySelector(':scope > .msg-hover-footer');
            const okActions = okWrap.querySelector(':scope > .block-hover-bar');
            const okWrapRect = okWrap.getBoundingClientRect();
            const okBubbleRect = okBubble.getBoundingClientRect();

            const replyWrap = document.querySelector('[data-msg-id=msg_c_dispatch]');
            const replyFooter = replyWrap.querySelector(':scope > .msg-hover-footer');
            const replyActions = replyWrap.querySelector('.md-block .block-hover-bar');
            const rows = [...replyWrap.querySelectorAll('.coord-dispatch-row')];
            const w1Row = replyWrap.querySelector('.coord-dispatch-row[data-jump-thread="{w1}"]');
            const w2Row = replyWrap.querySelector('.coord-dispatch-row[data-jump-thread="{w2}"]');
            const resolveWrap = document.querySelector('[data-msg-id=msg_c_resolve]');
            const mentionWrap = document.querySelector('[data-msg-id=msg_c_mention]');
            const longBubble = document.querySelector('[data-msg-id=msg_u_long] > .msg-bubble');
            return {{
                okBubbleWidth: Math.round(okBubbleRect.width),
                okWrapWidth: Math.round(okWrapRect.width),
                okRightDelta: Math.abs(okBubbleRect.right - okWrapRect.right),
                okLeftOffset: Math.round(okBubbleRect.left - okWrapRect.left),
                okMetaDisplay: getComputedStyle(okMeta).display,
                okFooterOpacity: Number(getComputedStyle(okFooter).opacity),
                okActionsOpacity: Number(getComputedStyle(okActions).opacity),
                okActionsPointer: getComputedStyle(okActions).pointerEvents,
                replyFooterOpacity: Number(getComputedStyle(replyFooter).opacity),
                replyActionsOpacity: Number(getComputedStyle(replyActions).opacity),
                replyFooterDuplicateActions: replyFooter.querySelectorAll('.msg-hover-actions').length,
                topDispatchStripCount: replyWrap.querySelectorAll('.dispatched-strip').length,
                dispatchRowIds: rows.map(r => r.dataset.jumpThread),
                resolveDispatchRowCount: resolveWrap.querySelectorAll('.coord-dispatch-rows, .coord-dispatch-row').length,
                mentionDispatchRowCount: mentionWrap.querySelectorAll('.coord-dispatch-rows, .coord-dispatch-row').length,
                w1Running: w1Row.classList.contains('is-running'),
                w1OrbVisible: Boolean(w1Row.querySelector('.status-dot.running .work-orb-svg')?.checkVisibility()),
                w1DotCount: w1Row.querySelectorAll('.coord-dispatch-state circle.work-orb-dot').length,
                w1BranchSvg: Boolean(w1Row.querySelector('svg.coord-dispatch-branch')),
                w1ThreadSvg: Boolean(w1Row.querySelector('svg.coord-dispatch-icon')),
                w2Status: w2Row.dataset.threadStatus,
                w2StateIcoDisplay: getComputedStyle(w2Row.querySelector('.coord-dispatch-state-ico')).display,
                w2DoneSvg: Boolean(w2Row.querySelector('svg.coord-dispatch-state-svg.is-done')),
                longBubbleOverflow: longBubble.scrollWidth - longBubble.clientWidth,
                docOverflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
            }};
        }})()""")
        self.assertLess(resting["okBubbleWidth"], 120, resting)
        self.assertGreater(resting["okWrapWidth"], 400, resting)
        self.assertLessEqual(resting["okRightDelta"], 2.0, resting)
        self.assertGreater(resting["okLeftOffset"], 250, resting)
        self.assertEqual(resting["okMetaDisplay"], "none", resting)
        self.assertEqual(resting["okFooterOpacity"], 0, resting)
        self.assertEqual(resting["okActionsOpacity"], 0, resting)
        self.assertEqual(resting["okActionsPointer"], "none", resting)
        self.assertEqual(resting["replyFooterOpacity"], 0, resting)
        self.assertEqual(resting["replyActionsOpacity"], 0, resting)
        self.assertEqual(resting["replyFooterDuplicateActions"], 0, resting)
        self.assertEqual(resting["topDispatchStripCount"], 0, resting)
        self.assertEqual(resting["dispatchRowIds"], [w1, w2], resting)
        self.assertEqual(resting["resolveDispatchRowCount"], 0, resting)
        self.assertEqual(resting["mentionDispatchRowCount"], 0, resting)
        self.assertTrue(resting["w1Running"], resting)
        self.assertTrue(resting["w1OrbVisible"], resting)
        self.assertEqual(resting["w1DotCount"], 2, resting)
        self.assertTrue(resting["w1BranchSvg"] and resting["w1ThreadSvg"], resting)
        self.assertEqual(resting["w2Status"], "done", resting)
        self.assertIn(resting["w2StateIcoDisplay"], ("flex", "inline-flex"), resting)
        self.assertTrue(resting["w2DoneSvg"], resting)
        self.assertLessEqual(resting["longBubbleOverflow"], 1, resting)
        self.assertEqual(resting["docOverflow"], 0, resting)

        capture_dir = os.environ.get("TERRACE_CAPTURE_MICRO_UX_DIR")
        if capture_dir:
            Path(capture_dir).mkdir(parents=True, exist_ok=True)
            shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (Path(capture_dir) / "desktop-dark-resting.png").write_bytes(base64.b64decode(shot["data"]))

        # Hover Coordinator message directly below a worker_report row:
        # block hover bar must never overlap worker_report, .activity-fold, or bottom .msg-hover-footer!
        res_x, res_y = await self.point_inside("[data-msg-id=msg_c_resolve] .md-block[data-block-idx='0']")
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": res_x, "y": res_y})
        await self.wait(
            "Number(getComputedStyle(q('[data-msg-id=msg_c_resolve] > .msg-hover-footer')).opacity) > 0.9 && "
            "Number(getComputedStyle(q('[data-msg-id=msg_c_resolve] .md-block .block-hover-bar')).opacity) > 0.9"
        )
        resolve_geom = await self.cdp.eval_js("""(() => {
            const overlaps = (a, b) => !(a.right <= b.left + 0.5 || a.left >= b.right - 0.5 || a.bottom <= b.top + 0.5 || a.top >= b.bottom - 0.5);
            const wrap = document.querySelector('[data-msg-id=msg_c_resolve]');
            const footer = wrap.querySelector(':scope > .msg-hover-footer');
            const actions = wrap.querySelector('.md-block .block-hover-bar');
            // Only the summary is interactive. The collapsed details spans the whole row.
            const fold = wrap.querySelector(':scope > .activity-fold > summary');
            const reportWrap = document.querySelector('[data-msg-id=msg_w2_report]');
            const reportTime = reportWrap.querySelector('.event-fold-time');
            const wr = wrap.getBoundingClientRect();
            const fr = footer.getBoundingClientRect();
            const ar = actions.getBoundingClientRect();
            const foldr = fold.getBoundingClientRect();
            const rr = reportWrap.getBoundingClientRect();
            const rtr = reportTime.getBoundingClientRect();
            return {
                overlapsReport: overlaps(ar, rr),
                overlapsReportTime: overlaps(ar, rtr),
                overlapsActivityFold: overlaps(ar, foldr),
                overlapsFooter: overlaps(ar, fr),
                rightAligned: Math.abs(ar.right - wr.right) <= 1.5,
            };
        })()""")
        self.assertFalse(resolve_geom["overlapsReport"], resolve_geom)
        self.assertFalse(resolve_geom["overlapsReportTime"], resolve_geom)
        self.assertFalse(resolve_geom["overlapsActivityFold"], resolve_geom)
        self.assertFalse(resolve_geom["overlapsFooter"], resolve_geom)
        self.assertTrue(resolve_geom["rightAligned"], resolve_geom)

        if capture_dir:
            shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (Path(capture_dir) / "desktop-dark-hover-resolve.png").write_bytes(base64.b64decode(shot["data"]))

        # Hover assistant dispatch message: quiet timestamp & top-right block hover pill fade in without overlapping msg_u_ok bubble.
        rx, ry = await self.point_inside("[data-msg-id=msg_c_dispatch] .md-block[data-block-idx='0']")
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": rx, "y": ry})
        await self.wait(
            "Number(getComputedStyle(q('[data-msg-id=msg_c_dispatch] > .msg-hover-footer')).opacity) > 0.9 && "
            "Number(getComputedStyle(q('[data-msg-id=msg_c_dispatch] .md-block .block-hover-bar')).opacity) > 0.9"
        )
        hovered = await self.cdp.eval_js("""(() => {
            const overlaps = (a, b) => !(a.right <= b.left + 0.5 || a.left >= b.right - 0.5 || a.bottom <= b.top + 0.5 || a.top >= b.bottom - 0.5);
            const wrap = document.querySelector('[data-msg-id=msg_c_dispatch]');
            const prevBubble = document.querySelector('[data-msg-id=msg_u_ok] > .msg-bubble');
            const timeEl = wrap.querySelector('.msg-rel-time');
            const replyBtn = wrap.querySelector('.block-reply-btn');
            const copyBtn = wrap.querySelector('.block-copy-btn');
            const moreBtn = wrap.querySelector('.block-more-btn');
            const actions = wrap.querySelector('.md-block .block-hover-bar');
            const footer = wrap.querySelector(':scope > .msg-hover-footer');
            const ar = actions.getBoundingClientRect();
            const pr = prevBubble.getBoundingClientRect();
            const fr = footer.getBoundingClientRect();
            return {
                relText: timeEl.textContent.trim(),
                relTitle: timeEl.title.trim(),
                actionsPointer: getComputedStyle(actions).pointerEvents,
                replySvg: Boolean(replyBtn.querySelector('svg.ico')),
                copySvg: Boolean(copyBtn.querySelector('svg.ico')),
                moreSvg: Boolean(moreBtn.querySelector('svg.ico')),
                overlapsPrevBubble: overlaps(ar, pr),
                overlapsFooter: overlaps(ar, fr),
            };
        })()""")
        self.assertEqual(hovered["relText"], "3m ago", hovered)
        self.assertTrue(bool(hovered["relTitle"]), hovered)
        self.assertEqual(hovered["actionsPointer"], "auto", hovered)
        self.assertTrue(hovered["replySvg"] and hovered["copySvg"] and hovered["moreSvg"], hovered)
        self.assertFalse(hovered["overlapsPrevBubble"], hovered)
        self.assertFalse(hovered["overlapsFooter"], hovered)

        # Stub clipboard writeText to verify Copy block & More -> Copy full message.
        await self.cdp.eval_js("""(() => {
            window.__copiedText = null;
            Object.defineProperty(navigator, 'clipboard', {
                configurable: true,
                value: { writeText: async (txt) => { window.__copiedText = txt; } },
            });
        })()""")
        await self.click("[data-msg-id=msg_c_dispatch] .block-copy-btn")
        await self.wait("q('[data-msg-id=msg_c_dispatch] .block-copy-btn.is-copied') && window.__copiedText")
        copied_block = await self.cdp.eval_js("window.__copiedText")
        self.assertIn("Starting on it: checking alert behavior on the sample workload", copied_block)

        await self.cdp.eval_js("window.__copiedText = null")
        await self.click("[data-msg-id=msg_c_dispatch] .block-more-btn")
        await self.wait("q('.block-more-menu:not(.hidden) .block-more-copy-full')")
        await self.click(".block-more-menu .block-more-copy-full")
        await self.wait("window.__copiedText")
        copied_full = await self.cdp.eval_js("window.__copiedText")
        self.assertIn(f"(thread://{w1})", copied_full)

        # Move away, then test keyboard :focus-within reveal on the user message + zero overlap with msg_u_long bubble or ok bubble.
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": 10, "y": 10})
        await self.wait("Number(getComputedStyle(q('[data-msg-id=msg_c_dispatch] > .msg-hover-footer')).opacity) < 0.1")
        await self.cdp.eval_js("document.querySelector('[data-msg-id=msg_u_ok] .msg-copy-btn').focus()")
        await self.wait(
            "Number(getComputedStyle(q('[data-msg-id=msg_u_ok] > .msg-hover-footer')).opacity) > 0.9 && "
            "Number(getComputedStyle(q('[data-msg-id=msg_u_ok] > .block-hover-bar')).opacity) > 0.9"
        )
        user_focus_geom = await self.cdp.eval_js("""(() => {
            const overlaps = (a, b) => !(a.right <= b.left + 0.5 || a.left >= b.right - 0.5 || a.bottom <= b.top + 0.5 || a.top >= b.bottom - 0.5);
            const wrap = document.querySelector('[data-msg-id=msg_u_ok]');
            const prevBubble = document.querySelector('[data-msg-id=msg_u_long] > .msg-bubble');
            const bubble = wrap.querySelector(':scope > .msg-bubble');
            const footer = wrap.querySelector(':scope > .msg-hover-footer');
            const timeEl = wrap.querySelector('.msg-rel-time');
            const actions = wrap.querySelector(':scope > .block-hover-bar');
            const wr = wrap.getBoundingClientRect();
            const pr = prevBubble.getBoundingClientRect();
            const br = bubble.getBoundingClientRect();
            const fr = footer.getBoundingClientRect();
            const ar = actions.getBoundingClientRect();
            return {
                relText: timeEl.textContent.trim(),
                aboveBubble: ar.bottom <= br.top + 1,
                overlapsPrevBubble: overlaps(ar, pr),
                overlapsBubble: overlaps(ar, br),
                overlapsFooter: overlaps(ar, fr),
                rightAligned: Math.abs(ar.right - wr.right) <= 1.5,
            };
        })()""")
        self.assertEqual(user_focus_geom["relText"], "4m ago", user_focus_geom)
        self.assertTrue(user_focus_geom["aboveBubble"], user_focus_geom)
        self.assertFalse(user_focus_geom["overlapsPrevBubble"], user_focus_geom)
        self.assertFalse(user_focus_geom["overlapsBubble"], user_focus_geom)
        self.assertFalse(user_focus_geom["overlapsFooter"], user_focus_geom)
        self.assertTrue(user_focus_geom["rightAligned"], user_focus_geom)
        await self.cdp.eval_js("document.activeElement.blur()")

        # Hover running worker sub-row -> live step-plan popover opens ABOVE row and never flickers across micro-moves.
        w1_box = await self.cdp.eval_js(f"""(() => {{
            const r = document.querySelector('.coord-dispatch-row[data-jump-thread="{w1}"]').getBoundingClientRect();
            return {{ left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width, height: r.height }};
        }})()""")
        await self.cdp.send("Input.dispatchMouseEvent", {
            "type": "mouseMoved",
            "x": w1_box["left"] + 40,
            "y": (w1_box["top"] + w1_box["bottom"]) / 2,
        })
        await self.wait("q('.dispatch-plan-popover.is-open:not(.hidden)')")
        pop_info = await self.cdp.eval_js(f"""(() => {{
            const pop = document.querySelector('.dispatch-plan-popover');
            const row = document.querySelector('.coord-dispatch-row[data-jump-thread="{w1}"]');
            const pr = pop.getBoundingClientRect();
            const rr = row.getBoundingClientRect();
            const steps = [...pop.querySelectorAll('.dispatch-popover-step')];
            return {{
                count: pop.querySelector('.dispatch-popover-count')?.textContent.trim(),
                statuses: steps.map(s => s.dataset.status),
                hasDoneSvg: Boolean(pop.querySelector('.dispatch-step-ico.is-done')),
                hasSpinSvg: Boolean(pop.querySelector('.dispatch-step-ico.is-spinning')),
                hasPendingSvg: Boolean(pop.querySelector('.dispatch-step-ico.is-pending')),
                aboveRow: pr.bottom <= rr.top + 1,
                popLeft: pr.left,
                popTop: pr.top,
                popBottom: pr.bottom,
                popRight: pr.right,
            }};
        }})()""")
        self.assertEqual(pop_info["count"], "1/4", pop_info)
        self.assertEqual(pop_info["statuses"], ["done", "in_progress", "pending", "pending"], pop_info)
        self.assertTrue(pop_info["hasDoneSvg"] and pop_info["hasSpinSvg"] and pop_info["hasPendingSvg"], pop_info)
        self.assertTrue(pop_info["aboveRow"], pop_info)

        if capture_dir:
            shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (Path(capture_dir) / "desktop-dark-hover-popover.png").write_bytes(base64.b64decode(shot["data"]))

        # Micro-move cursor along the row onto the pulsing dots and upward into the popover: zero flicker!
        for x, y in (
            (w1_box["left"] + w1_box["width"] * 0.55, (w1_box["top"] + w1_box["bottom"]) / 2),
            (w1_box["right"] - 12, (w1_box["top"] + w1_box["bottom"]) / 2),
            (w1_box["left"] + 40, w1_box["top"] - 4),
            (pop_info["popLeft"] + 40, pop_info["popBottom"] - 14),
        ):
            await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": x, "y": y})
            await asyncio.sleep(0.06)
            still_open = await self.cdp.eval_js("Boolean(document.querySelector('.dispatch-plan-popover.is-open:not(.hidden)'))")
            self.assertTrue(still_open, f"Popover flickered closed at ({x}, {y})")

        # Hover second worker (no plan steps) -> switches smoothly to concise fallback popover.
        w2x, w2y = await self.point_inside(f'.coord-dispatch-row[data-jump-thread="{w2}"]')
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": w2x, "y": w2y})
        await self.wait("q('.dispatch-plan-popover.is-open .dispatch-popover-fallback')?.textContent.includes('No step plan')")

        # Move cursor away -> popover hides smoothly.
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": 10, "y": 10})
        await self.wait("Boolean(q('.dispatch-plan-popover.hidden'))")

        # The live update must remove the orb and restore the static completion mark.
        async with self.websocket() as ws:
            self.api(f"/api/threads/{w1}", "PATCH", {"status": "done"})
            await self.event(ws, "thread.updated", lambda d: d["thread"]["id"] == w1 and d["thread"]["status"] == "done")
        await self.wait(
            f"q('.coord-dispatch-row[data-jump-thread=\"{w1}\"][data-thread-status=\"done\"]') && "
            f"!q('.coord-dispatch-row[data-jump-thread=\"{w1}\"].is-running')"
        )
        self.assertTrue(await self.cdp.eval_js(f"""(() => {{
            const row = document.querySelector('.coord-dispatch-row[data-jump-thread="{w1}"]');
            const state = row.querySelector('.coord-dispatch-state');
            return !state.querySelector('.work-orb-svg') && !state.querySelector('.coord-dispatch-working').checkVisibility()
                && state.querySelector('.status-dot.done').title === state.getAttribute('aria-label')
                && state.querySelector('.coord-dispatch-state-svg.is-done').checkVisibility();
        }})()"""))

        # Mark unread from here works via the block More (⋯) popover menu.
        async with self.websocket() as ws:
            await self.cdp.eval_js("document.querySelector('[data-msg-id=msg_c_dispatch] .block-more-btn').click()")
            await self.wait("q('.block-more-menu:not(.hidden) .mark-unread-btn.msg-read-action')")
            await self.click(".block-more-menu .mark-unread-btn.msg-read-action")
            await self.event(ws, "thread.read", lambda d: d["thread_id"] == cid and d["unread_count"] > 0)
        await self.wait("q('.unread-divider')?.dataset.beforeMessage === 'msg_c_dispatch'")
        await self.click(".unread-divider-pill button")
        await self.wait("!q('.unread-divider')")

        # Light theme snapshot check (optional visual capture) before clicking dispatch row.
        if capture_dir:
            await self.choose_theme("light", via_js=True)
            await self.wait("document.documentElement.dataset.theme === 'light'")
            await self.cdp.send("Input.dispatchMouseEvent", {
                "type": "mouseMoved",
                "x": w1_box["left"] + 40,
                "y": (w1_box["top"] + w1_box["bottom"]) / 2,
            })
            await self.wait("q('.dispatch-plan-popover.is-open:not(.hidden)')")
            shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (Path(capture_dir) / "desktop-light-hover-popover.png").write_bytes(base64.b64decode(shot["data"]))
            await self.choose_theme("dark", via_js=True)
            await self.wait("document.documentElement.dataset.theme === 'dark'")

        # Clicking the sub-row hides popover and opens Worker 1 in the right split pane.
        await self.click(f'.coord-dispatch-row[data-jump-thread="{w1}"]')
        await self.wait(
            f"Boolean(q('.dispatch-plan-popover.hidden')) && "
            f"q('#worker-pane')?.checkVisibility() && "
            f"q('#worker-active-thread-title')?.textContent.trim() === 'Test alerts with the sample workload'"
        )

        # Warm localStorage cache reload must still hydrate and keep dispatch sub-rows without duplicate non-dispatch rows.
        await self.cdp.reload()
        await self.wait(
            f"q('[data-msg-id=msg_c_dispatch] .coord-dispatch-row[data-jump-thread=\"{w1}\"]') && "
            f"q('[data-msg-id=msg_c_dispatch] .coord-dispatch-row[data-jump-thread=\"{w2}\"]') && "
            f"document.querySelectorAll('[data-msg-id=msg_c_resolve] .coord-dispatch-row').length === 0"
        )

        # Mobile 390x844 (touch / hover: none): tap plain prose in block toggles .block-active, compact right user bubble, ZH parity.
        await self.open(390, 844, mobile=True, thread=cid)
        await self.wait("q('[data-msg-id=msg_u_ok] .msg-bubble') && q('[data-msg-id=msg_c_dispatch] .coord-dispatch-rows')")
        # Tap near the start of msg_c_dispatch ("Starting on it:") so we don't hit the inline thread link in the middle.
        tap_pt = await self.cdp.eval_js("""(() => {
            const p = document.querySelector('[data-msg-id=msg_c_dispatch] .md-block[data-block-idx="0"] p');
            const r = p.getBoundingClientRect();
            return { x: r.left + 14, y: r.top + 10 };
        })()""")
        await self.touch("Start", (tap_pt["x"], tap_pt["y"]))
        await self.touch("End")
        await self.wait(
            "q('[data-msg-id=msg_c_dispatch] .md-block[data-block-idx=\"0\"].block-active') && "
            "Number(getComputedStyle(q('[data-msg-id=msg_c_dispatch] .md-block .block-hover-bar')).opacity) > 0.9"
        )
        mobile_metrics = await self.cdp.eval_js("""(() => {
            const okWrap = document.querySelector('[data-msg-id=msg_u_ok]');
            const okBubble = okWrap.querySelector(':scope > .msg-bubble');
            const okWrapRect = okWrap.getBoundingClientRect();
            const okBubbleRect = okBubble.getBoundingClientRect();
            const replyWrap = document.querySelector('[data-msg-id=msg_c_dispatch]');
            const footer = replyWrap.querySelector(':scope > .msg-hover-footer');
            const bar = replyWrap.querySelector('.md-block .block-hover-bar');
            const copyRect = replyWrap.querySelector('.block-copy-btn').getBoundingClientRect();
            const replyRect = replyWrap.querySelector('.block-reply-btn').getBoundingClientRect();
            const longBubble = document.querySelector('[data-msg-id=msg_u_long] > .msg-bubble');
            return {
                okWidth: Math.round(okBubbleRect.width),
                okRightDelta: Math.abs(okBubbleRect.right - okWrapRect.right),
                footerOpacity: Number(getComputedStyle(footer).opacity),
                barOpacity: Number(getComputedStyle(bar).opacity),
                barPointer: getComputedStyle(bar).pointerEvents,
                copySize: Math.round(copyRect.width),
                replySize: Math.round(replyRect.width),
                longBubbleOverflow: longBubble.scrollWidth - longBubble.clientWidth,
                docOverflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
                msgOverflow: document.querySelector('#messages-container').scrollWidth - document.querySelector('#messages-container').clientWidth,
            };
        })()""")
        self.assertLess(mobile_metrics["okWidth"], 120, mobile_metrics)
        self.assertLessEqual(mobile_metrics["okRightDelta"], 2.0, mobile_metrics)
        self.assertGreater(mobile_metrics["footerOpacity"], 0.9, mobile_metrics)
        self.assertGreater(mobile_metrics["barOpacity"], 0.9, mobile_metrics)
        self.assertEqual(mobile_metrics["barPointer"], "auto", mobile_metrics)
        self.assertGreaterEqual(mobile_metrics["copySize"], 28, mobile_metrics)
        self.assertGreaterEqual(mobile_metrics["replySize"], 28, mobile_metrics)
        self.assertLessEqual(mobile_metrics["longBubbleOverflow"], 1, mobile_metrics)
        self.assertEqual(mobile_metrics["docOverflow"], 0, mobile_metrics)
        self.assertEqual(mobile_metrics["msgOverflow"], 0, mobile_metrics)

        # Verify ZH localization of relative timestamps and block action labels on mobile, then restore EN.
        await self.open_phone_sidebar()
        await self.toggle_language(touch=True)
        await self.wait("document.documentElement.lang === 'zh-CN'")
        zh_labels = await self.cdp.eval_js("""(() => ({
            okTime: document.querySelector('[data-msg-id=msg_u_ok] .msg-rel-time')?.textContent.trim(),
            replyTime: document.querySelector('[data-msg-id=msg_c_dispatch] .msg-rel-time')?.textContent.trim(),
            copyAria: document.querySelector('[data-msg-id=msg_c_dispatch] .block-copy-btn')?.getAttribute('aria-label'),
            replyAria: document.querySelector('[data-msg-id=msg_c_dispatch] .block-reply-btn')?.getAttribute('aria-label'),
        }))()""")
        self.assertEqual(zh_labels["okTime"], "4 分钟前", zh_labels)
        self.assertEqual(zh_labels["replyTime"], "3 分钟前", zh_labels)
        self.assertEqual(zh_labels["copyAria"], "复制此块", zh_labels)
        self.assertEqual(zh_labels["replyAria"], "回复", zh_labels)
        await self.toggle_language(touch=True)
        await self.wait("document.documentElement.lang === 'en'")

    async def _open_wide_image_preview(self):
        project = self.new_project("Wide gallery")
        tid = project["coordinator"]["id"]
        sheet = self.root / "gallery.png"
        sheet.write_bytes(solid_png(2800, 850))
        self.set_reply(f"[Gallery](file://{sheet})")
        await self.open(1536, 1160, thread=tid)
        async with self.websocket() as ws:
            self.api(f"/api/threads/{tid}/messages", "POST", {"content": "Show the gallery"})
            await self.event(ws, "message.done", lambda event: event["thread_id"] == tid)
        await self.click(".role-assistant .local-file-ref")
        await self.wait("""q('#fp-body img')?.naturalWidth === 2800 &&
            new DOMMatrix(getComputedStyle(q('.modal-preview')).transform).isIdentity""")

    @go_chrome_harness.file_scope("host")
    async def test_wide_image_fit_resize_and_pan(self):
        await self._open_wide_image_preview()
        for width, height, mobile in ((1536, 1160, False), (390, 844, True), (1280, 720, False)):
            await self.cdp.set_viewport(width, height, mobile=mobile)
            fit = await self.cdp.eval_js("""(() => {
                const q = s => document.querySelector('#modal-file-preview ' + s);
                const img = q('.lightbox-img').getBoundingClientRect();
                const wrap = q('.preview-img-wrap').getBoundingClientRect();
                return {
                    width: img.width, height: img.height, margin: wrap.height - img.height,
                    label: q('.preview-img-zoom-level').textContent,
                    outside: q('#fp-outside').checkVisibility(),
                    controls: ['#fp-open-new', '#fp-copy-path', '#fp-download', '.modal-close',
                               '[data-zoom-action="actual"]'].every(selector => {
                        const el = q(selector), r = el.getBoundingClientRect();
                        return el.contains(document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2));
                    }),
                };
            })()""")
            self.assertGreater(fit["width"], width * (0.8 if mobile else 0.9), fit)
            self.assertAlmostEqual(fit["height"], fit["width"] * 850 / 2800, delta=1)
            self.assertLess(fit["margin"], 50, fit)
            self.assertEqual(fit["label"], f'{int(fit["width"] * 100 / 2800 + 0.5)}%')
            self.assertTrue(fit["outside"])
            self.assertTrue(fit["controls"])

        await self.click('#fp-body [data-zoom-action="actual"]')
        await self.wait("q('#fp-body img').width === 2800 && q('#fp-body img').height === 850")
        for kind, x, y in (("mousePressed", 760, 500), ("mouseMoved", 510, 360), ("mouseReleased", 510, 360)):
            await self.cdp.send("Input.dispatchMouseEvent", {
                "type": kind, "button": "left", "buttons": 0 if kind == "mouseReleased" else 1,
                "clickCount": 1, "x": x, "y": y,
            })
        await self.wait("""q('#fp-body .preview-img-wrap').scrollLeft > 200 &&
            q('#fp-body .preview-img-wrap').scrollTop > 100""")
        await self.cdp.eval_js("document.querySelector('#fp-body .preview-img-wrap').scrollTo(5000, 5000)")
        await self.wait("""q('#fp-body img').getBoundingClientRect().right <=
            q('#fp-body .preview-img-wrap').getBoundingClientRect().right &&
            q('#fp-body img').getBoundingClientRect().bottom <=
            q('#fp-body .preview-img-wrap').getBoundingClientRect().bottom""")
        await self.cdp.eval_js("document.querySelector('#fp-body .preview-img-wrap').scrollTo(0, 0)")
        await self.wait("""q('#fp-body img').getBoundingClientRect().left >=
            q('#fp-body .preview-img-wrap').getBoundingClientRect().left &&
            q('#fp-body img').getBoundingClientRect().top >=
            q('#fp-body .preview-img-wrap').getBoundingClientRect().top""")
        await self.click("#modal-file-preview .modal-close")
        await self.wait("!q('#modal-file-preview').checkVisibility()")
        await self.click(".role-assistant .local-file-ref")
        await self.wait("""q('#fp-body img')?.naturalWidth === 2800 &&
            q('#fp-body .preview-img-stage').dataset.zoomMode === 'fit' &&
            !q('#fp-body .preview-img-wrap').scrollLeft && !q('#fp-body .preview-img-wrap').scrollTop""")

    @go_chrome_harness.file_scope("host")
    async def test_interrupted_image_pan(self):
        await self._open_wide_image_preview()
        wrap = "document.querySelector('#fp-body .preview-img-wrap')"

        async def mouse(kind, x, buttons):
            await self.cdp.send("Input.dispatchMouseEvent", {
                "type": kind, "button": "left" if buttons or kind == "mouseReleased" else "none",
                "buttons": buttons, "clickCount": 1, "x": x, "y": 500,
            })

        for interruption in ("missed pointerup", "lost capture"):
            with self.subTest(interruption=interruption):
                await self.click('#fp-body [data-zoom-action="actual"]')
                await self.wait("q('#fp-body img').width === 2800")
                await mouse("mousePressed", 800, 1)
                await mouse("mouseMoved", 700, 1)
                if interruption == "lost capture":
                    # Release after the next move completes the image-to-wrap transfer.
                    await self.cdp.eval_js(f"""{wrap}.addEventListener('pointermove',
                        e => e.currentTarget.releasePointerCapture(e.pointerId), {{once: true}})""")
                await mouse("mouseMoved", 600, 1)
                self.assertEqual(await self.cdp.eval_js(f"{wrap}.scrollLeft"), 200)
                await mouse("mouseMoved", 500, 0 if interruption == "missed pointerup" else 1)
                interrupted = await self.cdp.eval_js(f"{wrap}.scrollLeft")
                # Motion without a fresh press must not resume the interrupted drag.
                await mouse("mouseMoved", 400, 1)
                resumed = await self.cdp.eval_js(f"{wrap}.scrollLeft")
                await mouse("mouseReleased", 400, 0)
                self.assertEqual((interrupted, resumed), (200, 200))

    @go_chrome_harness.file_scope("host")
    async def test_tall_portrait_and_landscape_image_preview_zoom_desktop_and_mobile(self):
        project = self.new_project("ImagePreviewZoom")
        pid, tid = project["project"]["id"], project["coordinator"]["id"]

        # Place the tall portrait screenshot in a hidden dot-directory outside the project workspace
        # to simulate paths like /home/user/.config/demo-agent/scratch/screenshots/mobile-chat-header-light.png.
        outside_dir = self.root / ".config" / "demo-agent" / "scratch" / "screenshots"
        outside_dir.mkdir(parents=True)
        portrait_path = outside_dir / "mobile-chat-header-light.png"
        landscape_path = outside_dir / "desktop-single-header-light.png"
        portrait_bytes = solid_png(780, 1688)
        landscape_bytes = solid_png(1440, 900)
        portrait_path.write_bytes(portrait_bytes)
        landscape_path.write_bytes(landscape_bytes)

        def upload_png(filename, data):
            request = urllib.request.Request(
                f"{self.base}/api/projects/{pid}/uploads",
                data=data,
                headers={"X-Filename": filename, "X-Thread-ID": tid, "Content-Type": "image/png"},
            )
            with HTTP.open(request, timeout=5) as response:
                return json.load(response)["attachment"]

        att_landscape = upload_png("desktop-single-header-light.png", landscape_bytes)
        att_portrait = upload_png("mobile-chat-header-light.png", portrait_bytes)

        reply = (
            f"![Desktop 1440x900 header](file://{landscape_path})\n\n"
            f"![Mobile 390x844 chat header](file://{portrait_path})"
        )
        self.set_reply(reply)
        await self.open(1440, 900, mobile=False, thread=tid)
        async with self.websocket() as ws:
            self.api(f"/api/threads/{tid}/messages", "POST", {
                "content": "Review landscape and tall portrait screenshots",
                "attachment_ids": [att_landscape["id"], att_portrait["id"]],
            })
            await self.event(ws, "message.done", lambda event: event["thread_id"] == tid)

        measure_js = """(modalSel) => {
            const modal = document.querySelector(modalSel);
            const stage = modal.querySelector('.preview-img-stage');
            const wrap = modal.querySelector('.preview-img-wrap');
            const img = modal.querySelector('.preview-img-wrap img.lightbox-img');
            const fpBody = modal.querySelector('#fp-body');
            const w = wrap.getBoundingClientRect();
            const r = img.getBoundingClientRect();
            const natRatio = img.naturalWidth / img.naturalHeight;
            const renRatio = r.width / r.height;
            return {
                mode: stage.dataset.zoomMode,
                scale: Number(stage.dataset.zoomScale),
                levelText: modal.querySelector('.preview-img-zoom-level')?.textContent,
                dimsText: modal.querySelector('.preview-img-dims')?.textContent,
                naturalW: img.naturalWidth,
                naturalH: img.naturalHeight,
                natRatio,
                renRatio,
                ratioDiff: Math.abs(natRatio - renRatio),
                imgTop: r.top, imgBottom: r.bottom, imgLeft: r.left, imgRight: r.right,
                imgW: r.width, imgH: r.height,
                wrapTop: w.top, wrapBottom: w.bottom, wrapLeft: w.left, wrapRight: w.right,
                wrapClientW: wrap.clientWidth, wrapClientH: wrap.clientHeight,
                wrapScrollW: wrap.scrollWidth, wrapScrollH: wrap.scrollHeight,
                wrapScrollTop: wrap.scrollTop, wrapScrollLeft: wrap.scrollLeft,
                fpBodyOverflow: fpBody ? Math.max(
                    fpBody.scrollHeight - fpBody.clientHeight,
                    fpBody.scrollWidth - fpBody.clientWidth
                ) : 0,
                docOverflowX: document.documentElement.scrollWidth - document.documentElement.clientWidth,
            };
        }"""

        async def verify_modal(modal_sel, trigger_js, expected_w, expected_h, *, mobile, check_keys):
            await self.cdp.eval_js(trigger_js)
            await self.wait(
                f"q({json.dumps(modal_sel)}).checkVisibility()"
                f" && q({json.dumps(modal_sel + ' .preview-img-wrap img.lightbox-img')})?.complete"
                f" && q({json.dumps(modal_sel + ' .preview-img-wrap img.lightbox-img')})?.naturalWidth === {expected_w}"
            )
            await self.wait(
                f"q({json.dumps(modal_sel + ' .preview-img-dims')})?.textContent === {json.dumps(f'{expected_w} × {expected_h}')}"
            )
            # The opening transform scales getBoundingClientRect() measurements.
            await self.wait(f"""(() => {{
                const card = q({json.dumps(modal_sel + ' .modal-card')});
                const matrix = new DOMMatrix(getComputedStyle(card).transform);
                return matrix.a === 1 && matrix.d === 1 && matrix.e === 0 && matrix.f === 0;
            }})()""")
            fit = await self.cdp.eval_js(f"({measure_js})({json.dumps(modal_sel)})")
            self.assertEqual((fit["naturalW"], fit["naturalH"]), (expected_w, expected_h), fit)
            self.assertEqual(fit["mode"], "fit", fit)
            self.assertLessEqual(fit["ratioDiff"], 0.005, fit)
            self.assertGreaterEqual(fit["imgTop"], fit["wrapTop"] - 0.5, fit)
            self.assertLessEqual(fit["imgBottom"], fit["wrapBottom"] + 0.5, fit)
            self.assertGreaterEqual(fit["imgLeft"], fit["wrapLeft"] - 0.5, fit)
            self.assertLessEqual(fit["imgRight"], fit["wrapRight"] + 0.5, fit)
            self.assertLessEqual(fit["wrapScrollH"], fit["wrapClientH"] + 1, fit)
            self.assertLessEqual(fit["wrapScrollW"], fit["wrapClientW"] + 1, fit)
            self.assertLessEqual(fit["fpBodyOverflow"], 1, fit)
            self.assertEqual(fit["docOverflowX"], 0, fit)

            # Click the image to toggle Fit -> 100% zoom and inspect top-to-bottom scrolling.
            await self.cdp.eval_js(f"document.querySelector({json.dumps(modal_sel + ' .preview-img-wrap img.lightbox-img')}).click()")
            await self.wait(f"q({json.dumps(modal_sel + ' .preview-img-stage')}).dataset.zoomMode === 'zoom'")
            zoom_top = await self.cdp.eval_js(f"({measure_js})({json.dumps(modal_sel)})")
            self.assertEqual(zoom_top["mode"], "zoom", zoom_top)
            self.assertEqual(zoom_top["levelText"], "100%", zoom_top)
            self.assertGreater(zoom_top["imgH"], fit["imgH"] + 20, (fit, zoom_top))
            self.assertLessEqual(zoom_top["ratioDiff"], 0.005, zoom_top)
            self.assertEqual(zoom_top["wrapScrollTop"], 0, zoom_top)
            # Top edge must be cleanly visible at scrollTop = 0 (never clipped into negative flex space).
            self.assertGreaterEqual(zoom_top["imgTop"], zoom_top["wrapTop"] - 1, zoom_top)
            self.assertGreaterEqual(zoom_top["imgLeft"], zoom_top["wrapLeft"] - 1, zoom_top)

            # Scroll to the bottom edge and verify the bottom of the image is reachable.
            await self.cdp.eval_js(
                f"(() => {{ const w = document.querySelector({json.dumps(modal_sel + ' .preview-img-wrap')}); w.scrollTop = w.scrollHeight; }})()"
            )
            zoom_bottom = await self.cdp.eval_js(f"({measure_js})({json.dumps(modal_sel)})")
            self.assertGreater(zoom_bottom["wrapScrollTop"], 0, zoom_bottom)
            self.assertLessEqual(zoom_bottom["imgBottom"], zoom_bottom["wrapBottom"] + 1, zoom_bottom)

            # Toolbar Fit button restores Fit mode cleanly; + zooms in from Fit; keyboard 0/1 work on desktop.
            fit_btn = json.dumps(f'{modal_sel} [data-zoom-action="fit"]')
            in_btn = json.dumps(f'{modal_sel} [data-zoom-action="in"]')
            await self.cdp.eval_js(f"document.querySelector({fit_btn}).click()")
            await self.wait(f"q({json.dumps(modal_sel + ' .preview-img-stage')}).dataset.zoomMode === 'fit'")
            await self.cdp.eval_js(f"document.querySelector({in_btn}).click()")
            await self.wait(f"q({json.dumps(modal_sel + ' .preview-img-stage')}).dataset.zoomMode === 'zoom'")
            stepped = await self.cdp.eval_js(f"({measure_js})({json.dumps(modal_sel)})")
            self.assertGreater(stepped["imgH"], fit["imgH"] + 10, (fit, stepped))

            if check_keys:
                await self.wait(f"document.activeElement && q({json.dumps(modal_sel)}).contains(document.activeElement)")
                await self.press("0", 48)
                await self.wait(f"q({json.dumps(modal_sel + ' .preview-img-stage')}).dataset.zoomMode === 'fit'")
                await self.press("-", 189)
                # Minus key at or below 25% Fit must never zoom IN.
                after_minus = await self.cdp.eval_js(f"({measure_js})({json.dumps(modal_sel)})")
                self.assertLessEqual(after_minus["imgH"], fit["imgH"] + 1, (fit, after_minus))
                await self.press("1", 49)
                await self.wait(
                    f"q({json.dumps(modal_sel + ' .preview-img-stage')}).dataset.zoomMode === 'zoom'"
                    f" && q({json.dumps(modal_sel + ' .preview-img-zoom-level')}).textContent === '100%'"
                )
                await self.press("0", 48)
                await self.wait(f"q({json.dumps(modal_sel + ' .preview-img-stage')}).dataset.zoomMode === 'fit'")

            await self.click(f"{modal_sel} .modal-close", touch=mobile)
            await self.wait(f"!q({json.dumps(modal_sel)}).checkVisibility()")

        for width, height, mobile in ((1440, 900, False), (1280, 720, False), (390, 844, True)):
            await self.cdp.set_viewport(width, height, mobile=mobile)
            await self.wait(
                f"innerWidth === {width} && innerHeight === {height}"
                " && document.querySelectorAll('.role-assistant .md-media-img-btn img').length === 2"
                " && [...document.querySelectorAll('.role-assistant .md-media-img-btn img')].every(i => i.complete && i.naturalWidth > 0)"
                " && document.querySelectorAll('.role-user .msg-att-img-btn img').length === 2"
                " && [...document.querySelectorAll('.role-user .msg-att-img-btn img')].every(i => i.complete && i.naturalWidth > 0)"
            )
            inline = await self.cdp.eval_js("""[...document.querySelectorAll('.role-assistant .md-media-img-btn img')].map(img => {
                const r = img.getBoundingClientRect();
                return {
                    w: img.naturalWidth, h: img.naturalHeight,
                    diff: Math.abs(img.naturalWidth / img.naturalHeight - r.width / r.height),
                };
            })""")
            self.assertEqual([(item["w"], item["h"]) for item in inline], [(1440, 900), (780, 1688)], inline)
            self.assertTrue(all(item["diff"] <= 0.01 for item in inline), inline)

            # Cross the message boundary from the last upload to the first inline image.
            await self.cdp.eval_js("document.querySelectorAll('.role-user .msg-att-img-btn')[1].click()")
            await self.wait("q('#img-modal-counter').textContent === '2 / 4'")
            await self.press("ArrowRight", 39)
            await self.wait("""(() => {
                const inline = q('.role-assistant .md-media-img-btn img');
                return q('#img-modal-counter').textContent === '3 / 4' &&
                    q('#img-modal-preview').src === inline.src &&
                    q('#img-modal-download').href === inline.src + '&download=1' &&
                    q('#img-modal-download').download === 'desktop-single-header-light.png';
            })()""")
            await self.press("Escape", 27)
            await self.wait("!q('#modal-image').checkVisibility()")

            for idx, (exp_w, exp_h) in enumerate(((1440, 900), (780, 1688))):
                await verify_modal(
                    "#modal-image",
                    f"document.querySelectorAll('.role-assistant .md-media-img-btn')[{idx}].click()",
                    exp_w, exp_h, mobile=mobile, check_keys=(not mobile and idx == 1),
                )
                await verify_modal(
                    "#modal-image",
                    f"document.querySelectorAll('.role-user .msg-att-img-btn')[{idx}].click()",
                    exp_w, exp_h, mobile=mobile, check_keys=(not mobile and idx == 1),
                )

    async def test_mobile_block_left_swipe_reply_and_ios_tap_highlight(self):
        project = self.new_project("Mobile Swipe Reply")
        pid = project["project"]["id"]
        cid = project["coordinator"]["id"]
        wid = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Mobile swipe worker",
            "workspace_mode": "shared",
            "auto_start": False,
        })["thread"]["id"]

        now_utc = datetime.now(timezone.utc)
        ts1 = (now_utc - timedelta(minutes=6)).isoformat().replace("+00:00", "Z")
        ts2 = (now_utc - timedelta(minutes=4)).isoformat().replace("+00:00", "Z")
        ts3 = (now_utc - timedelta(minutes=2)).isoformat().replace("+00:00", "Z")

        coord_multi_md = "\n\n".join([
            "First summary block for top-edge touch placement and gesture verification.",
            "Second block reviews [the latency budget](https://example.com/budget) and mobile gesture polish.",
            "```bash\n" + ("echo wide_mobile_code_segment_for_horizontal_scroll " * 12).strip() + "\n```",
            "| Stage | Command | Benchmark | Notes | Owner | Status |\n"
            "| --- | --- | --- | --- | --- | --- |\n"
            "| Import | `demo-import --batch-size=64 --profile=strict` | 18.4 ms | Wide table horizontal scroll check | mobile-qa | Verified |",
        ])
        worker_md = (
            "Worker block zero overview.\n\n"
            "Worker block one verifies block swipe-reply alongside right-swipe back to Coordinator."
        )

        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.executemany(
                "INSERT INTO messages(id, thread_id, role, author_label, content, tool_calls_json, status, created_at) "
                "VALUES (?, ?, ?, ?, ?, ?, 'done', ?)",
                [
                    ("msg_user_1", cid, "user", "You",
                     "Please compare the batch latency and parser output before merge.", "[]", ts1),
                    ("msg_coord_multi", cid, "assistant", "claude:sonnet",
                     coord_multi_md, "[]", ts2),
                    ("msg_worker_1", wid, "assistant", "claude:sonnet",
                     worker_md, "[]", ts3),
                ],
            )
            db.execute("UPDATE threads SET last_read_message_id = 'msg_coord_multi', unread_count = 0, read_watermark_set = 1 WHERE id = ?", (cid,))
            db.execute("UPDATE threads SET last_read_message_id = 'msg_worker_1', unread_count = 0, read_watermark_set = 1 WHERE id = ?", (wid,))

        capture_dir = os.environ.get("TERRACE_CAPTURE_MOBILE_BLOCK_REPLY_DIR")
        if capture_dir:
            Path(capture_dir).mkdir(parents=True, exist_ok=True)

        async def save_shot(name: str):
            if not capture_dir:
                return
            shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (Path(capture_dir) / name).write_bytes(base64.b64decode(shot["data"]))

        async def assert_zero_overflow(label: str):
            ov = await self.cdp.eval_js("""(() => {
                const box = document.querySelector('#messages-container');
                return {
                    docScrollW: document.documentElement.scrollWidth,
                    innerW: window.innerWidth,
                    boxScrollW: box ? box.scrollWidth : 0,
                    boxClientW: box ? box.clientWidth : 0,
                };
            })()""")
            self.assertLessEqual(ov["docScrollW"], ov["innerW"], (label, ov))
            self.assertLessEqual(ov["boxScrollW"], ov["boxClientW"], (label, ov))

        await self.open(390, 844, mobile=True, thread=cid)
        await self.wait("q('[data-message-id=msg_coord_multi] .md-block[data-block-idx=\"3\"]')")
        await assert_zero_overflow("initial")

        # Spy on inline link inside block 1 and POST /messages payloads.
        await self.cdp.eval_js("""(() => {
            window.__linkClicks = 0;
            const link = document.querySelector('[data-message-id=msg_coord_multi] .md-block[data-block-idx="1"] a');
            link?.addEventListener('click', (e) => {
                e.preventDefault();
                window.__linkClicks += 1;
            });
            window.__sentBodies = [];
            const origFetch = window.fetch.bind(window);
            window.fetch = async (url, opts) => {
                if (String(url).includes('/messages') && opts?.method === 'POST') {
                    window.__sentBodies.push(JSON.parse(opts.body));
                }
                return origFetch(url, opts);
            };
        })()""")

        # 1. Left-swipe on assistant block 1 (starting directly on its inline link) -> mid-swipe indicator + quote-reply submit.
        b1_link = await self.point_inside('[data-message-id=msg_coord_multi] .md-block[data-block-idx="1"] a')
        t0 = time.time()
        await self.touch("Start", (b1_link[0], b1_link[1]), timestamp=t0)
        await self.touch("Move", (b1_link[0] - 24, b1_link[1]), timestamp=t0 + 0.04)
        await self.touch("Move", (b1_link[0] - 74, b1_link[1]), timestamp=t0 + 0.12)
        await self.wait(
            "q('#block-swipe-indicator') && !q('#block-swipe-indicator').classList.contains('hidden') && "
            "q('#block-swipe-indicator').dataset.ready === 'true'"
        )
        mid_swipe = await self.cdp.eval_js("""(() => {
            const blk = document.querySelector('[data-message-id=msg_coord_multi] .md-block[data-block-idx="1"]');
            const ind = document.querySelector('#block-swipe-indicator');
            const indRect = ind.getBoundingClientRect();
            const m = new DOMMatrix(getComputedStyle(blk).transform);
            return {
                dragging: blk.classList.contains('is-swipe-dragging'),
                tx: Math.round(m.e * 10) / 10,
                ready: ind.dataset.ready,
                indLeft: Math.round(indRect.left),
                indRight: Math.round(indRect.right),
                swipeHintHidden: document.querySelector('#swipe-hint').classList.contains('hidden'),
            };
        })()""")
        self.assertTrue(mid_swipe["dragging"], mid_swipe)
        self.assertLess(mid_swipe["tx"], -30, mid_swipe)
        self.assertGreaterEqual(mid_swipe["tx"], -56.5, mid_swipe)
        self.assertEqual(mid_swipe["ready"], "true", mid_swipe)
        self.assertGreaterEqual(mid_swipe["indLeft"], 0, mid_swipe)
        self.assertLessEqual(mid_swipe["indRight"], 390, mid_swipe)
        self.assertTrue(mid_swipe["swipeHintHidden"], mid_swipe)
        await assert_zero_overflow("mid-swipe")
        await save_shot("01-mid-swipe-indicator.png")

        await self.touch("End", timestamp=t0 + 0.16)
        await self.wait(
            "!q('#composer-reply-bar').classList.contains('hidden') && "
            "q('#block-swipe-indicator').classList.contains('hidden') && "
            "!q('[data-message-id=msg_coord_multi] .md-block[data-block-idx=\"1\"]').classList.contains('is-swipe-dragging') && "
            "!q('[data-message-id=msg_coord_multi] .md-block[data-block-idx=\"1\"]').classList.contains('is-swipe-returning') && "
            "!q('[data-message-id=msg_coord_multi] .md-block[data-block-idx=\"1\"]').style.transform"
        )
        post_swipe = await self.cdp.eval_js("""(() => ({
            excerpt: document.querySelector('#composer-reply-bar .composer-reply-excerpt')?.textContent || '',
            focused: document.activeElement === document.querySelector('#composer-input'),
            blockActive: document.querySelector('[data-message-id=msg_coord_multi] .md-block[data-block-idx="1"]').classList.contains('block-active'),
            linkClicks: window.__linkClicks,
        }))()""")
        self.assertIn("latency budget", post_swipe["excerpt"], post_swipe)
        self.assertTrue(post_swipe["focused"], post_swipe)
        self.assertFalse(post_swipe["blockActive"], post_swipe)
        self.assertEqual(post_swipe["linkClicks"], 0, post_swipe)
        await assert_zero_overflow("after-swipe")
        await save_shot("02-composer-quoted-block-reply.png")

        # Send the quoted block reply and verify exact reply_to payload (message_id + block_index=1).
        self.set_reply("Mobile block reply acknowledged.")
        await self.fill("#composer-input", "Confirmed on block 1")
        await self.click("#btn-send", touch=True)
        await self.wait("window.__sentBodies.length === 1 && q('#composer-reply-bar').classList.contains('hidden')")
        sent_block_reply = await self.cdp.eval_js("window.__sentBodies[0]")
        self.assertEqual(sent_block_reply["reply_to"]["message_id"], "msg_coord_multi", sent_block_reply)
        self.assertEqual(sent_block_reply["reply_to"]["block_index"], 1, sent_block_reply)
        self.assertIn("latency budget", sent_block_reply["reply_to"]["excerpt"], sent_block_reply)
        await self.wait("document.body.textContent.includes('Mobile block reply acknowledged.')")

        # 2. Sub-threshold drag and touchcancel reset cleanly without setting a reply target or .block-active.
        b0_pt = await self.point_inside('[data-message-id=msg_coord_multi] .md-block[data-block-idx="0"]')
        t1 = time.time()
        await self.touch("Start", (b0_pt[0], b0_pt[1]), timestamp=t1)
        await self.touch("Move", (b0_pt[0] - 26, b0_pt[1]), timestamp=t1 + 0.35)
        await self.touch("End", timestamp=t1 + 0.45)
        await self.wait(
            "q('#composer-reply-bar').classList.contains('hidden') && "
            "!q('[data-message-id=msg_coord_multi] .md-block[data-block-idx=\"0\"]').style.transform && "
            "!q('[data-message-id=msg_coord_multi] .md-block[data-block-idx=\"0\"]').classList.contains('block-active')"
        )
        t2 = time.time()
        await self.touch("Start", (b0_pt[0], b0_pt[1]), timestamp=t2)
        await self.touch("Move", (b0_pt[0] - 70, b0_pt[1]), timestamp=t2 + 0.08)
        await self.wait("q('#block-swipe-indicator').dataset.ready === 'true'")
        await self.touch("Cancel", timestamp=t2 + 0.10)
        await self.wait(
            "q('#composer-reply-bar').classList.contains('hidden') && "
            "q('#block-swipe-indicator').classList.contains('hidden') && "
            "!q('[data-message-id=msg_coord_multi] .md-block[data-block-idx=\"0\"]').classList.contains('is-swipe-dragging') && "
            "!q('[data-message-id=msg_coord_multi] .md-block[data-block-idx=\"0\"]').style.transform"
        )

        # 3. Left-swipe on a user message bubble populates reply target for that user message.
        user_pt = await self.point_inside('[data-message-id=msg_user_1] > .msg-bubble')
        await self.swipe((user_pt[0], user_pt[1]), (user_pt[0] - 32, user_pt[1]), (user_pt[0] - 80, user_pt[1]))
        await self.wait(
            "!q('#composer-reply-bar').classList.contains('hidden') && "
            "q('#composer-reply-bar .composer-reply-excerpt').textContent.includes('compare the batch latency')"
        )
        await self.click("#composer-reply-bar .composer-reply-cancel", touch=True)
        await self.wait("q('#composer-reply-bar').classList.contains('hidden')")
        await self.cdp.eval_js("document.activeElement?.blur()")

        # 4. Left-swipe starting inside a wide horizontally-scrollable <pre> (and wide table) defers to horizontal scroll.
        await self.cdp.eval_js(
            "document.querySelector('[data-message-id=msg_coord_multi] .md-block[data-block-idx=\"2\"] pre code').style.whiteSpace = 'pre'"
        )
        pre_pt = await self.point_inside('[data-message-id=msg_coord_multi] .md-block[data-block-idx="2"] pre')
        self.assertTrue(await self.cdp.eval_js("""(() => {
            const pre = document.querySelector('[data-message-id=msg_coord_multi] .md-block[data-block-idx="2"] pre');
            return pre.scrollWidth > pre.clientWidth + 2;
        })()"""))
        await self.swipe((pre_pt[0], pre_pt[1]), (pre_pt[0] - 42, pre_pt[1]), (pre_pt[0] - 110, pre_pt[1]))
        await self.wait(
            "q('[data-message-id=msg_coord_multi] .md-block[data-block-idx=\"2\"] pre').scrollLeft > 0 && "
            "q('#composer-reply-bar').classList.contains('hidden') && "
            "q('#block-swipe-indicator').classList.contains('hidden')"
        )
        table_pt = await self.point_inside('[data-message-id=msg_coord_multi] .md-block[data-block-idx="3"] .md-table-wrap')
        self.assertTrue(await self.cdp.eval_js("""(() => {
            const wrap = document.querySelector('[data-message-id=msg_coord_multi] .md-block[data-block-idx="3"] .md-table-wrap');
            return wrap.scrollWidth > wrap.clientWidth + 2;
        })()"""))
        await self.swipe((table_pt[0], table_pt[1]), (table_pt[0] - 42, table_pt[1]), (table_pt[0] - 110, table_pt[1]))
        await self.wait(
            "q('[data-message-id=msg_coord_multi] .md-block[data-block-idx=\"3\"] .md-table-wrap').scrollLeft > 0 && "
            "q('#composer-reply-bar').classList.contains('hidden')"
        )
        # Let any compositor horizontal fling momentum finish so Chromium does not consume the
        # next tap as a fling-stop gesture instead of synthesizing a click.
        await self.cdp.eval_js("""new Promise((resolve) => {
            const wrap = document.querySelector('[data-message-id=msg_coord_multi] .md-block[data-block-idx="3"] .md-table-wrap');
            let last = wrap.scrollLeft;
            let stableSince = performance.now();
            const deadline = stableSince + 1500;
            function tick(now) {
                const cur = wrap.scrollLeft;
                if (Math.abs(cur - last) > 0.5) {
                    last = cur;
                    stableSince = now;
                }
                if (now - stableSince >= 160 || now >= deadline) return resolve(cur);
                requestAnimationFrame(tick);
            }
            requestAnimationFrame(tick);
        })""")

        # 5. Fallback tap gesture: iOS Safari cursor: pointer, visible .block-active highlight, comfortable buttons,
        #    viewport-contained floating bar, and tapping wide <pre> block -> Reply button works.
        b1_plain = await self.cdp.eval_js("""(() => {
            const blk = document.querySelector('[data-message-id=msg_coord_multi] .md-block[data-block-idx="1"]');
            blk.scrollIntoView({ block: 'center', inline: 'nearest' });
            const r = blk.getBoundingClientRect();
            return { x: Math.round(r.left + 16), y: Math.round(r.top + 10) };
        })()""")
        await self.touch("Start", (b1_plain["x"], b1_plain["y"]))
        await self.touch("End")
        await self.wait(
            "q('[data-message-id=msg_coord_multi] .md-block[data-block-idx=\"1\"].block-active') && "
            "Number(getComputedStyle(q('[data-message-id=msg_coord_multi] .md-block[data-block-idx=\"1\"] > .block-hover-bar')).opacity) > 0.9"
        )
        tap_metrics = await self.cdp.eval_js("""(() => {
            const blk = document.querySelector('[data-message-id=msg_coord_multi] .md-block[data-block-idx="1"]');
            const userBubble = document.querySelector('[data-message-id=msg_user_1] > .msg-bubble');
            const bar = blk.querySelector(':scope > .block-hover-bar');
            const replyBtn = bar.querySelector('.block-reply-btn');
            const box = document.querySelector('#messages-container').getBoundingClientRect();
            const barRect = bar.getBoundingClientRect();
            const btnRect = replyBtn.getBoundingClientRect();
            const blkStyle = getComputedStyle(blk);
            const marker = getComputedStyle(blk, '::before');
            return {
                blockCursor: blkStyle.cursor,
                userBubbleCursor: getComputedStyle(userBubble).cursor,
                bgColor: blkStyle.backgroundColor,
                markerVisible: marker.content !== 'none' && Number(marker.opacity) > 0,
                markerFits: blk.getBoundingClientRect().left + parseFloat(marker.left) >= box.left,
                markerSize: [parseFloat(marker.left), parseFloat(marker.width)],
                btnW: Math.round(btnRect.width),
                btnH: Math.round(btnRect.height),
                insideBox: barRect.top >= box.top - 1 && barRect.bottom <= box.bottom + 1 &&
                           barRect.left >= box.left - 1 && barRect.right <= box.right + 1,
            };
        })()""")
        self.assertEqual(tap_metrics["blockCursor"], "pointer", tap_metrics)
        self.assertEqual(tap_metrics["userBubbleCursor"], "pointer", tap_metrics)
        self.assertEqual(tap_metrics["bgColor"], "rgba(0, 0, 0, 0)", tap_metrics)
        self.assertTrue(tap_metrics["markerVisible"], tap_metrics)
        self.assertTrue(tap_metrics["markerFits"], tap_metrics)
        self.assertEqual(tap_metrics["markerSize"], [-8, 2.5], tap_metrics)
        self.assertGreaterEqual(tap_metrics["btnW"], 32, tap_metrics)
        self.assertGreaterEqual(tap_metrics["btnH"], 32, tap_metrics)
        self.assertTrue(tap_metrics["insideBox"], tap_metrics)
        await save_shot("03-tapped-active-block-highlight.png")

        # Tapping the wide <pre> block also activates .block-active and lets Reply button quote the code block.
        pre_tap = await self.cdp.eval_js("""(() => {
            const pre = document.querySelector('[data-message-id=msg_coord_multi] .md-block[data-block-idx="2"] pre');
            pre.scrollIntoView({ block: 'center', inline: 'nearest' });
            const r = pre.getBoundingClientRect();
            return { x: Math.round(r.left + 20), y: Math.round(r.bottom - 12) };
        })()""")
        await self.touch("Start", (pre_tap["x"], pre_tap["y"]))
        await self.touch("End")
        await self.wait(
            "q('[data-message-id=msg_coord_multi] .md-block[data-block-idx=\"2\"].block-active') && "
            "Number(getComputedStyle(q('[data-message-id=msg_coord_multi] .md-block[data-block-idx=\"2\"] > .block-hover-bar')).opacity) > 0.9"
        )
        await self.click('[data-message-id=msg_coord_multi] .md-block[data-block-idx="2"] > .block-hover-bar .block-reply-btn', touch=True)
        await self.wait(
            "!q('#composer-reply-bar').classList.contains('hidden') && "
            "q('#composer-reply-bar .composer-reply-excerpt').textContent.includes('wide_mobile_code_segment') && "
            "!q('[data-message-id=msg_coord_multi] .md-block.block-active')"
        )
        await self.click("#composer-reply-bar .composer-reply-cancel", touch=True)
        await self.wait("q('#composer-reply-bar').classList.contains('hidden')")
        await self.cdp.eval_js("document.activeElement?.blur()")
        # Wait for the ResizeObserver on #composer-wrap to settle before scrolling block 0 to the top edge.
        await self.cdp.eval_js("new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))")

        # Top-edge clipping guard on first-child block 0 (uses .bar-below / .bar-inside cleanly inside viewport).
        await self.cdp.eval_js("document.querySelector('#messages-container').style.paddingBottom = '240px'")
        await self.cdp.eval_js("new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))")
        target_top = await self.cdp.eval_js("""(() => {
            const box = document.querySelector('#messages-container');
            const blk = document.querySelector('[data-message-id=msg_coord_multi] .md-block[data-block-idx="0"]');
            const boxRect = box.getBoundingClientRect();
            const blkRect = blk.getBoundingClientRect();
            return Math.max(0, Math.round(box.scrollTop + blkRect.top - boxRect.top - 4));
        })()""")
        await self.scroll_chat_to(target_top)
        b0_top = await self.cdp.eval_js("""(() => {
            const blk = document.querySelector('[data-message-id=msg_coord_multi] .md-block[data-block-idx="0"]');
            const r = blk.getBoundingClientRect();
            return { x: Math.round(r.left + 20), y: Math.round(r.top + 12) };
        })()""")
        await self.touch("Start", (b0_top["x"], b0_top["y"]))
        await self.touch("End")
        await self.wait("q('[data-message-id=msg_coord_multi] .md-block[data-block-idx=\"0\"].block-active')")
        top_bar_check = await self.cdp.eval_js("""(() => {
            const box = document.querySelector('#messages-container').getBoundingClientRect();
            const blk = document.querySelector('[data-message-id=msg_coord_multi] .md-block[data-block-idx="0"]');
            const bar = blk.querySelector(':scope > .block-hover-bar').getBoundingClientRect();
            return {
                placed: blk.classList.contains('bar-below') || blk.classList.contains('bar-inside'),
                insideTop: bar.top >= box.top - 1,
                insideBottom: bar.bottom <= box.bottom + 1,
                insideLeft: bar.left >= box.left - 1,
                insideRight: bar.right <= box.right + 1,
            };
        })()""")
        self.assertTrue(top_bar_check["placed"], top_bar_check)
        self.assertTrue(
            top_bar_check["insideTop"] and top_bar_check["insideBottom"]
            and top_bar_check["insideLeft"] and top_bar_check["insideRight"],
            top_bar_check,
        )
        await self.cdp.eval_js("document.querySelector('#messages-container').style.paddingBottom = ''")

        # 6. Coexistence with existing swipe navigation:
        #    Coordinator right-swipe -> opens Sidebar; Sidebar left-swipe -> closes Sidebar;
        #    Worker left-swipe on block -> quotes Worker block; Worker right-swipe -> returns to Coordinator.
        coord_nav = await self.point_inside('[data-message-id=msg_coord_multi] .md-block[data-block-idx="0"]')
        await self.swipe((60, coord_nav[1]), (160, coord_nav[1]), (260, coord_nav[1]))
        await self.visible("#sidebar-backdrop.open")
        await self.swipe((230, 320), (140, 320), (50, 320))
        await self.wait("!q('#sidebar-backdrop').checkVisibility()")

        coord_nav = await self.point_inside('[data-message-id=msg_coord_multi] .md-block[data-block-idx="0"]')
        await self.swipe((60, coord_nav[1]), (160, coord_nav[1]), (260, coord_nav[1]))
        await self.visible("#sidebar-backdrop.open")
        await self.wait("Math.abs(new DOMMatrix(getComputedStyle(q('#sidebar')).transform).e) < 0.5")
        await self.click(f'.thread-item[data-thread-id="{wid}"]', touch=True)
        await self.wait(f"location.hash === '#thread/{wid}' && q('[data-message-id=msg_worker_1] .md-block[data-block-idx=\"1\"]')")

        wb1_pt = await self.point_inside('[data-message-id=msg_worker_1] .md-block[data-block-idx="1"]')
        await self.swipe((wb1_pt[0], wb1_pt[1]), (wb1_pt[0] - 32, wb1_pt[1]), (wb1_pt[0] - 80, wb1_pt[1]))
        await self.wait(
            "!q('#composer-reply-bar').classList.contains('hidden') && "
            "q('#composer-reply-bar .composer-reply-excerpt').textContent.includes('Worker block one')"
        )
        await self.click("#composer-reply-bar .composer-reply-cancel", touch=True)
        await self.wait("q('#composer-reply-bar').classList.contains('hidden')")
        await self.cdp.eval_js("document.activeElement?.blur()")

        wb0_pt = await self.point_inside('[data-message-id=msg_worker_1] .md-block[data-block-idx="0"]')
        await self.swipe((60, wb0_pt[1]), (160, wb0_pt[1]), (260, wb0_pt[1]))
        await self.wait(f"location.hash === '#thread/{cid}'")
        await assert_zero_overflow("final")

    @go_chrome_harness.file_scope("workspace")
    async def test_desktop_in_progress_upload_visibility_and_workspace_scope(self):
        await self.verify_in_progress_upload_visibility(1440, 900, mobile=False)

    @go_chrome_harness.file_scope("workspace")
    async def test_mobile_in_progress_upload_visibility_and_workspace_scope(self):
        await self.verify_in_progress_upload_visibility(390, 844, mobile=True)

    async def verify_in_progress_upload_visibility(self, width, height, *, mobile=False):
        project = self.new_project("Upload Visibility")
        pid, cid = project["project"]["id"], project["coordinator"]["id"]
        wid = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Upload Worker", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]

        await self.open(width, height, mobile=mobile, thread=cid)
        self.assertEqual(self.api("/api/meta")["file_scope"], "workspace")

        # Install a controllable fetch gate for /uploads and /library/upload so
        # we can deterministically inspect the live in-progress uploading UI.
        await self.cdp.eval_js("""(() => {
            const origFetch = window.fetch.bind(window);
            window.__heldUploads = [];
            window.__abortedUploads = [];
            window.__failNextFilename = null;
            window.__holdUploads = true;
            window.fetch = (url, opts = {}) => {
                const u = String(url);
                const isUpload = opts.method === 'POST' && (u.endsWith('/uploads') || u.endsWith('/library/upload'));
                if (!isUpload || !window.__holdUploads) return origFetch(url, opts);
                const fname = decodeURIComponent(opts.headers?.['X-Filename'] || '');
                return new Promise((resolve, reject) => {
                    const entry = {
                        url: u, fname, released: false, aborted: false,
                        release() {
                            if (this.released || this.aborted) return;
                            this.released = true;
                            if (window.__failNextFilename && window.__failNextFilename === fname) {
                                window.__failNextFilename = null;
                                resolve(new Response(JSON.stringify({ detail: 'File too large (max 25 MiB)' }), {
                                    status: 413, headers: { 'Content-Type': 'application/json' },
                                }));
                                return;
                            }
                            origFetch(url, opts).then(resolve, reject);
                        },
                    };
                    if (opts.signal) {
                        const onAbort = () => {
                            entry.aborted = true;
                            window.__abortedUploads.push(fname);
                            reject(new DOMException('Aborted', 'AbortError'));
                        };
                        if (opts.signal.aborted) return onAbort();
                        opts.signal.addEventListener('abort', onAbort, { once: true });
                    }
                    window.__heldUploads.push(entry);
                });
            };
        })()""")

        photo = self.root / "in-progress-photo.png"
        photo.write_bytes(solid_png(320, 240))
        notes = self.root / "in-progress-notes.txt"
        notes.write_text("Uploaded file body for visibility check.\n", encoding="utf-8")

        # 1. Stage photo + file while uploads are held in flight.
        await self.stage_composer_files([photo, notes])
        await self.wait("""(() => {
            const rail = q('#composer-attachments');
            if (!rail || rail.classList.contains('hidden')) return false;
            const img = rail.querySelector('.att-chip-image.is-uploading img.att-chip-thumb');
            const file = rail.querySelector('.att-chip-file.is-uploading');
            return Boolean(img && img.src.startsWith('blob:') && img.complete && img.naturalWidth > 0 && file);
        })()""")

        in_progress = await self.cdp.eval_js("""(() => {
            const rail = document.querySelector('#composer-attachments');
            const box = document.querySelector('#composer-box').getBoundingClientRect();
            const row = rail.getBoundingClientRect();
            const chips = [...rail.children];
            const rects = chips.map(c => c.getBoundingClientRect());
            const img = chips[0].querySelector('img.att-chip-thumb');
            const sendBtn = document.querySelector('#btn-send');
            return {
                count: chips.length,
                photoClasses: chips[0].className,
                photoStatus: chips[0].dataset.uploadStatus,
                photoBlob: img?.src?.startsWith('blob:') || false,
                photoDims: [img?.naturalWidth || 0, img?.naturalHeight || 0],
                photoBadge: chips[0].querySelector('.att-chip-upload-badge')?.textContent.trim() || '',
                photoSpinner: Boolean(chips[0].querySelector('.att-upload-spinner')),
                fileClasses: chips[1].className,
                fileStatus: chips[1].dataset.uploadStatus,
                fileName: chips[1].querySelector('.att-chip-name')?.textContent.trim() || '',
                fileStatusText: chips[1].querySelector('.att-chip-status')?.textContent.trim() || '',
                fileSpinner: Boolean(chips[1].querySelector('.att-upload-spinner')),
                sendDisabled: sendBtn.disabled,
                sendUploading: sendBtn.dataset.uploading || '',
                rowVisible: row.top >= box.top && row.bottom <= box.bottom + 1 && row.height <= 72,
                centerSpread: Math.max(...rects.map(r => r.top + r.height / 2)) - Math.min(...rects.map(r => r.top + r.height / 2)),
                overflow: document.documentElement.scrollWidth - innerWidth,
            };
        })()""")
        self.assertEqual(in_progress["count"], 2, in_progress)
        self.assertEqual(in_progress["photoStatus"], "uploading", in_progress)
        self.assertTrue(in_progress["photoBlob"] and in_progress["photoDims"] == [320, 240], in_progress)
        self.assertTrue(in_progress["photoSpinner"] and in_progress["photoBadge"], in_progress)
        self.assertEqual(in_progress["fileStatus"], "uploading", in_progress)
        self.assertEqual(in_progress["fileName"], "in-progress-notes.txt", in_progress)
        self.assertTrue(in_progress["fileSpinner"] and "Uploading" in in_progress["fileStatusText"], in_progress)
        self.assertTrue(in_progress["sendDisabled"] and in_progress["sendUploading"] == "1", in_progress)
        self.assertTrue(in_progress["rowVisible"] and in_progress["centerSpread"] <= 1, in_progress)
        self.assertEqual(in_progress["overflow"], 0, in_progress)

        # 2. Test failed upload + dismiss AND cancel-in-flight without stuck placeholders.
        bad_file = self.root / "too-big.png"
        bad_file.write_bytes(solid_png(64, 64))
        await self.cdp.eval_js("window.__failNextFilename = 'too-big.png'")
        await self.stage_composer_files([bad_file])
        await self.wait("window.__heldUploads.some(e => e.fname === 'too-big.png')")
        await self.cdp.eval_js("window.__heldUploads.find(e => e.fname === 'too-big.png').release()")
        await self.wait("q('#composer-attachments .att-chip.is-upload-error .att-chip-retry')?.checkVisibility()")
        await self.click("#composer-attachments .att-chip.is-upload-error .att-chip-rm", touch=mobile)
        await self.wait("!q('#composer-attachments .att-chip.is-upload-error') && q('#composer-attachments').childElementCount === 2")

        cancel_file = self.root / "cancel-me.txt"
        cancel_file.write_text("Cancel while uploading\n", encoding="utf-8")
        await self.stage_composer_files([cancel_file])
        await self.wait("q('#composer-attachments').childElementCount === 3")
        await self.click('#composer-attachments .att-chip[title^="cancel-me.txt"] .att-chip-rm', touch=mobile)
        await self.wait("q('#composer-attachments').childElementCount === 2 && window.__abortedUploads.includes('cancel-me.txt')")

        # 3. Release file FIRST, then photo, proving exact slot order [photo, file] is preserved.
        await self.cdp.eval_js("window.__heldUploads.find(e => e.fname === 'in-progress-notes.txt').release()")
        await self.wait("""(() => {
            const chips = [...document.querySelectorAll('#composer-attachments .att-chip')];
            return chips.length === 2 && chips[0].dataset.uploadStatus === 'uploading' && Boolean(chips[1].dataset.attachmentId);
        })()""")
        await self.cdp.eval_js("window.__heldUploads.find(e => e.fname === 'in-progress-photo.png').release()")
        await self.wait("""(() => {
            const chips = [...document.querySelectorAll('#composer-attachments .att-chip')];
            const img = chips[0]?.querySelector('img.att-chip-thumb');
            return chips.length === 2 && Boolean(chips[0].dataset.attachmentId) && Boolean(chips[1].dataset.attachmentId) &&
                !q('#btn-send').disabled && img?.src.includes('/uploads/') && img.complete && img.naturalWidth === 320;
        })()""")

        # 4. Send with held reply -> verify optimistic + server-reconciled message both show photo & file.
        self.set_reply("Confirmed both attachments.", hold=True)
        await self.fill("#composer-input", "Please inspect the uploaded photo and notes.")
        async with self.websocket() as ws:
            await self.click("#btn-send", touch=mobile)
            await self.wait("""(() => {
                const img = q('.role-user .msg-att-img-btn img');
                const file = q('.role-user .msg-att-file');
                return Boolean(img && img.complete && img.naturalWidth === 320 && file && file.textContent.includes('in-progress-notes.txt'));
            })()""")
            (self.root / "release").touch()
            await self.event(ws, "message.done", lambda d: d["thread_id"] == cid)

        await self.wait("""(() => {
            const userMsgs = [...document.querySelectorAll('.msg-wrap.role-user')];
            if (userMsgs.length !== 1 || userMsgs[0].dataset.optimistic === '1') return false;
            const img = userMsgs[0].querySelector('.msg-att-img-btn img');
            const file = userMsgs[0].querySelector('.msg-att-file');
            return Boolean(img && img.complete && img.naturalWidth === 320 && file && file.textContent.includes('in-progress-notes.txt'));
        })()""")
        # Clicking the uploaded photo opens lightbox cleanly under workspace file scope.
        await self.click(".role-user .msg-att-img-btn", touch=mobile)
        await self.wait("q('#modal-image').checkVisibility() && q('#img-modal-preview').naturalWidth === 320")
        await self.wait("['prev', 'counter', 'next'].every(id => !q('#img-modal-' + id).checkVisibility())")
        await self.click("#modal-image .modal-close", touch=mobile)
        await self.wait("!q('#modal-image').checkVisibility()")

        # Verify uploaded files are also accessible via /files/info under TERRACE_FILE_SCOPE=workspace.
        uploads_res = self.api(f"/api/projects/{pid}/uploads")
        self.assertGreaterEqual(len(uploads_res["uploads"]), 2)
        for att in uploads_res["uploads"]:
            if att["filename"] in {"in-progress-photo.png", "in-progress-notes.txt"}:
                info = self.api(f"/api/projects/{pid}/files/info?path={urllib.request.quote(att['file_path'])}&literal=1")
                self.assertFalse(info["outside_workspace"], info)

        # 5. Library tab: verify in-progress upload card + saved photo thumbnail + modal image preview.
        if mobile:
            await self.open_phone_sidebar()
        await self.open_project_page_popup(touch=mobile)
        await self.click("#pp-tab-btn-library", touch=mobile)
        lib_photo = self.root / "library-diagram.png"
        lib_photo.write_bytes(solid_png(200, 140))
        root = await self.cdp.send("DOM.getDocument")
        lib_input = await self.cdp.send("DOM.querySelector", {
            "nodeId": root["root"]["nodeId"], "selector": "#file-input",
        })
        await self.cdp.send("DOM.setFileInputFiles", {
            "nodeId": lib_input["nodeId"], "files": [str(lib_photo)],
        })
        await self.wait("""(() => {
            const card = q('#library-list .library-upload-card.is-uploading');
            const img = card?.querySelector('img.library-card-thumb');
            return Boolean(card && img && img.src.startsWith('blob:') && img.complete && img.naturalWidth === 200);
        })()""")
        await self.cdp.eval_js("window.__heldUploads.find(e => e.fname === 'library-diagram.png').release()")
        await self.wait("""(() => {
            if (q('#library-list .library-upload-card')) return false;
            const img = q('#library-list .library-card-thumb');
            return Boolean(img && img.complete && img.naturalWidth === 200);
        })()""")
        await self.click("#library-list .info-card-title", touch=mobile)
        await self.wait("""(() => {
            const img = q('#lib-modal-media img.lib-modal-image');
            return q('#modal-library').checkVisibility() && img && img.complete && img.naturalWidth === 200;
        })()""")
        lib_overflow = await self.cdp.eval_js("document.documentElement.scrollWidth - innerWidth")
        self.assertEqual(lib_overflow, 0)
        await self.click("#modal-library .modal-close", touch=mobile)
        await self.close_project_page_popup(touch=mobile)

        # 6. On desktop, also verify Worker composer in-progress upload visibility!
        if not mobile:
            await self.click(f'.thread-item[data-thread-id="{wid}"]')
            await self.wait("q('#worker-pane') && !q('#worker-pane').hidden")
            worker_photo = self.root / "worker-snap.png"
            worker_photo.write_bytes(solid_png(180, 120))
            root = await self.cdp.send("DOM.getDocument")
            worker_input = await self.cdp.send("DOM.querySelector", {
                "nodeId": root["root"]["nodeId"], "selector": "#worker-pane input[type='file']",
            })
            await self.cdp.send("DOM.setFileInputFiles", {
                "nodeId": worker_input["nodeId"], "files": [str(worker_photo)],
            })
            await self.wait("""(() => {
                const rail = q('#worker-pane .composer-attachments');
                const img = rail?.querySelector('.att-chip-image.is-uploading img.att-chip-thumb');
                return Boolean(rail && !rail.classList.contains('hidden') && img && img.src.startsWith('blob:') && img.complete && img.naturalWidth === 180);
            })()""")
            await self.cdp.eval_js("window.__heldUploads.find(e => e.fname === 'worker-snap.png').release()")
            await self.wait("""(() => {
                const rail = q('#worker-pane .composer-attachments');
                const chip = rail?.querySelector('.att-chip-image:not(.is-uploading)');
                const img = chip?.querySelector('img.att-chip-thumb');
                return Boolean(chip?.dataset.attachmentId && img && img.src.includes('/uploads/') && img.complete && img.naturalWidth === 180);
            })()""")


def docx_bomb() -> bytes:
    """A .docx whose document part claims 1 KB but inflates to 110 MiB."""
    def entry(name, data, method, declared):
        return name.encode(), data, method, declared, zlib.crc32(data) if method == 0 else 0

    content_types = (
        b'<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">'
        b'<Default Extension="xml" ContentType="application/xml"/></Types>'
    )
    deflate = zlib.compressobj(9, zlib.DEFLATED, -15)
    block = b" " * (1 << 20)
    bomb = b"".join(deflate.compress(block) for _ in range(110)) + deflate.flush()
    entries = [entry("[Content_Types].xml", content_types, 0, len(content_types)), entry("word/document.xml", bomb, 8, 1024)]
    out, central = io.BytesIO(), io.BytesIO()
    for name, data, method, declared, crc in entries:
        offset = out.tell()
        out.write(struct.pack("<IHHHHHIIIHH", 0x04034B50, 20, 0, method, 0, 0, crc, len(data), declared, len(name), 0))
        out.write(name + data)
        central.write(struct.pack("<IHHHHHHIIIHHHHHII", 0x02014B50, 20, 20, 0, method, 0, 0, crc, len(data), declared,
                                  len(name), 0, 0, 0, 0, 0, offset))
        central.write(name)
    directory = central.getvalue()
    out.write(directory + struct.pack("<IHHHHIIH", 0x06054B50, 0, 0, len(entries), len(entries), len(directory), out.tell(), 0))
    return out.getvalue()


def docx_fixture() -> bytes:
    """A small fictional Word document with a heading, a table, an embedded image and hostile links."""
    w = 'xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"'
    r = 'xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"'
    drawing = (
        'xmlns:wp="http://schemas.openxmlformats.org/drawingml/2006/wordprocessingDrawing" '
        'xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" '
        'xmlns:pic="http://schemas.openxmlformats.org/drawingml/2006/picture" '
        'xmlns:v="urn:schemas-microsoft-com:vml"'
    )

    def run(text):
        return f'<w:r><w:t xml:space="preserve">{text}</w:t></w:r>'

    def para(text, style=""):
        props = f'<w:pPr><w:pStyle w:val="{style}"/></w:pPr>' if style else ""
        return f"<w:p>{props}{run(text)}</w:p>"

    def image(rel, name):
        return (
            f'<w:p><w:r><w:drawing><wp:inline><wp:extent cx="1905000" cy="952500"/><wp:docPr id="1" name="{name}"/>'
            '<a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/picture"><pic:pic>'
            f'<pic:nvPicPr><pic:cNvPr id="1" name="{name}"/><pic:cNvPicPr/></pic:nvPicPr>'
            f'<pic:blipFill><a:blip r:embed="{rel}"/><a:stretch><a:fillRect/></a:stretch></pic:blipFill>'
            '<pic:spPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="1905000" cy="952500"/></a:xfrm>'
            '<a:prstGeom prst="rect"/></pic:spPr></pic:pic></a:graphicData></a:graphic></wp:inline></w:drawing></w:r></w:p>'
        )

    def cell(text):
        return f'<w:tc><w:tcPr><w:tcW w:w="3000" w:type="dxa"/></w:tcPr>{para(text)}</w:tc>'

    rows = [("Item", "Count"), ("Planes shipped", "42"), ("Chisels sharpened", "17")]
    table = (
        '<w:tbl><w:tblPr><w:tblStyle w:val="TableGrid"/><w:tblW w:w="6000" w:type="dxa"/>'
        '<w:tblBorders>'
        + "".join(f'<w:{side} w:val="single" w:sz="4" w:space="0" w:color="808080"/>'
                  for side in ("top", "left", "bottom", "right", "insideH", "insideV"))
        + '</w:tblBorders></w:tblPr>'
        + "".join(f"<w:tr>{cell(a)}{cell(b)}</w:tr>" for a, b in rows)
        + "</w:tbl>"
    )
    body = (
        para("Quarterly Workshop Report", "Heading1")
        + para("This fictional report checks the Word preview.")
        + table
        + image("rIdImg", "chart.png")
        + image("rIdRemote", "remote.png")
        + f'<w:p><w:hyperlink r:id="rIdJs">{run("Run script link")}</w:hyperlink></w:p>'
        + f'<w:p><w:hyperlink r:id="rIdData">{run("Data link")}</w:hyperlink></w:p>'
        + f'<w:p><w:hyperlink r:id="rIdWeb">{run("Example website")}</w:hyperlink></w:p>'
        + f'<w:p><w:hyperlink w:anchor="appendix">{run("Go to appendix")}</w:hyperlink></w:p>'
        # A VML text box, and a shape whose fill tries to load a remote pattern.
        + '<w:p><w:r><w:pict><v:shape style="width:180pt;height:40pt">'
        f'<v:textbox><w:txbxContent>{para("Text box note")}</w:txbxContent></v:textbox></v:shape></w:pict></w:r></w:p>'
        + '<w:p><w:r><w:pict><v:rect style="width:60pt;height:20pt" fillcolor="url(https://tracker.invalid/fill.png)"/>'
        '</w:pict></w:r></w:p>'
        + '<w:p><w:r><w:br w:type="page"/></w:r></w:p>'
        + "".join(para(f"Workshop note {i + 1}.") for i in range(40))
        + f'<w:p><w:bookmarkStart w:id="0" w:name="appendix"/>{run("Appendix section")}<w:bookmarkEnd w:id="0"/></w:p>'
        + "".join(para(f"Appendix line {i + 1}.") for i in range(10))
        + '<w:sectPr><w:pgSz w:w="11906" w:h="16838"/>'
        '<w:pgMar w:top="1440" w:right="1440" w:bottom="1440" w:left="1440" w:header="720" w:footer="720"/></w:sectPr>'
    )
    files = {
        "[Content_Types].xml": (
            '<?xml version="1.0" encoding="UTF-8"?>'
            '<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">'
            '<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>'
            '<Default Extension="xml" ContentType="application/xml"/>'
            '<Default Extension="png" ContentType="image/png"/>'
            '<Override PartName="/word/document.xml" '
            'ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>'
            '<Override PartName="/word/styles.xml" '
            'ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.styles+xml"/></Types>'
        ),
        "_rels/.rels": (
            '<?xml version="1.0" encoding="UTF-8"?>'
            '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">'
            '<Relationship Id="rId1" '
            'Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" '
            'Target="word/document.xml"/></Relationships>'
        ),
        "word/_rels/document.xml.rels": (
            '<?xml version="1.0" encoding="UTF-8"?>'
            '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">'
            '<Relationship Id="rIdStyles" '
            'Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>'
            '<Relationship Id="rIdImg" '
            'Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/image" Target="media/chart.png"/>'
            '<Relationship Id="rIdRemote" '
            'Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/image" '
            'Target="https://tracker.invalid/pixel.png" TargetMode="External"/>'
            '<Relationship Id="rIdJs" '
            'Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/hyperlink" '
            'Target="javascript:top.__docxPwned=1" TargetMode="External"/>'
            '<Relationship Id="rIdData" '
            'Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/hyperlink" '
            'Target="data:text/html,&lt;script&gt;top.__docxPwned=2&lt;/script&gt;" TargetMode="External"/>'
            '<Relationship Id="rIdWeb" '
            'Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/hyperlink" '
            'Target="https://example.com/report" TargetMode="External"/></Relationships>'
        ),
        # A hostile font name tries to smuggle a remote background into the generated CSS.
        "word/styles.xml": (
            f'<?xml version="1.0" encoding="UTF-8"?><w:styles {w}>'
            '<w:docDefaults><w:rPrDefault><w:rPr>'
            '<w:rFonts w:ascii="Calibri;background:url(https://tracker.invalid/font.png)" '
            'w:hAnsi="x&lt;/style&gt;&lt;meta http-equiv=refresh content=0;url=https://tracker.invalid/&gt;"/>'
            '<w:sz w:val="22"/></w:rPr></w:rPrDefault></w:docDefaults>'
            '<w:style w:type="paragraph" w:styleId="Heading1"><w:name w:val="heading 1"/>'
            '<w:pPr><w:outlineLvl w:val="0"/><w:spacing w:after="160"/></w:pPr>'
            '<w:rPr><w:b/><w:color w:val="1F3864"/><w:sz w:val="40"/></w:rPr></w:style>'
            '<w:style w:type="table" w:styleId="TableGrid"><w:name w:val="Table Grid"/></w:style></w:styles>'
        ),
        "word/document.xml": (
            f'<?xml version="1.0" encoding="UTF-8"?><w:document {w} {r} {drawing}><w:body>{body}</w:body></w:document>'
        ),
    }
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w", zipfile.ZIP_DEFLATED) as archive:
        for name, text in files.items():
            archive.writestr(name, text)
        archive.writestr("word/media/chart.png", solid_png(200, 100))
    return buf.getvalue()


class GoChromeDocxPreviewTest(go_chrome_harness.GoChromeTest):
    async def test_desktop_docx_preview(self):
        await self.check_docx_preview(1440, 900)

    @go_chrome_harness.device_scale(2)
    async def test_mobile_docx_preview(self):
        await self.check_docx_preview(390, 844, mobile=True)

    async def check_docx_preview(self, width, height, *, mobile=False):
        capture_dir = os.environ.get("TERRACE_CAPTURE_DOCX_DIR")
        prefix = "mobile" if mobile else "desktop"

        async def save_shot(name):
            if not capture_dir:
                return
            Path(capture_dir).mkdir(parents=True, exist_ok=True)
            shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (Path(capture_dir) / f"docx-{prefix}-{name}.png").write_bytes(base64.b64decode(shot["data"]))

        project = self.new_project("Word Preview")
        pid, tid = project["project"]["id"], project["coordinator"]["id"]
        data = docx_fixture()
        workspace = self.scan / "word preview"
        (workspace / "report.docx").write_bytes(data)
        (workspace / "broken.docx").write_bytes(b"PK\x03\x04 this is not really an archive")
        bomb = docx_bomb()
        self.assertLess(len(bomb), 400_000)
        (workspace / "bomb.docx").write_bytes(bomb)
        request = urllib.request.Request(
            f"{self.base}/api/projects/{pid}/uploads", data=data,
            headers={"X-Filename": "attached-report.docx", "Content-Type": "application/octet-stream", "X-Thread-ID": tid},
        )
        with HTTP.open(request, timeout=5) as response:
            attachment = json.load(response)["attachment"]

        info = self.api(f"/api/projects/{pid}/files/info?path=report.docx&thread_id={tid}")
        self.assertEqual(info["preview_kind"], "docx")
        self.set_reply("![Report](report.docx)\n\n![Broken](broken.docx)\n\n![Bomb](bomb.docx)")
        await self.open(width, height, mobile=mobile, thread=tid)
        # The sandboxed preview frame runs out of process; attach to it so its requests are recorded too.
        await self.cdp.auto_attach_frames()
        async with self.websocket() as ws:
            self.api(f"/api/threads/{tid}/messages", "POST", {
                "content": "Preview these documents", "attachment_ids": [attachment["id"]],
            })
            await self.event(ws, "message.done", lambda event: event["thread_id"] == tid)
        await self.wait("document.querySelectorAll('.role-assistant .file-ref-link').length === 3 && !q('.msg-wrap.is-streaming')")
        await self.visible(".role-user .msg-att-file.is-previewable .msg-att-open")
        await save_shot("transcript")

        ready = "q('#modal-file-preview').checkVisibility() && q('#fp-body iframe.preview-docx-frame')?.dataset.ready === '1'"

        async def wait_ready():
            # Rendering takes about a second; allow for a loaded CI machine and report what the viewer shows.
            try:
                await self.cdp.wait_for(f"((q) => !!({ready}))(s => document.querySelector(s))", timeout=30)
            except AssertionError as err:
                shown = await self.cdp.eval_js("document.querySelector('#fp-body')?.innerText.slice(0, 300)")
                raise AssertionError(f"{err}; preview body: {shown!r}") from err

        async def frame_eval(expression):
            """Evaluates in the preview frame through a DevTools isolated world; the frame runs no page scripts."""
            targets = (await self.cdp.send("Target.getTargets"))["targetInfos"]
            frames = [t["targetId"] for t in targets if t["type"] == "iframe" and t["url"].startswith("blob:")]
            self.assertEqual(len(frames), 1, targets)
            sessions = [sid for sid, info in self.cdp.child_sessions.items() if info.get("targetId") == frames[0]]
            self.assertEqual(len(sessions), 1, self.cdp.child_sessions)
            world = await self.cdp.send("Page.createIsolatedWorld", {"frameId": frames[0], "worldName": "docx-test"},
                                        session_id=sessions[0])
            response = await self.cdp.send("Runtime.evaluate", {
                "expression": expression, "contextId": world["executionContextId"],
                "returnByValue": True, "awaitPromise": True,
            }, session_id=sessions[0])
            self.assertNotIn("exceptionDetails", response, response)
            return response["result"].get("value")

        frame_inspect = """(() => {
            const doc = document;
            const links = Object.fromEntries([...doc.querySelectorAll('a')].filter(a => a.textContent.trim())
                .map(a => [a.textContent.trim(), [a.getAttribute('href'), a.getAttribute('target'), a.getAttribute('rel')]]));
            const imgs = [...doc.querySelectorAll('img')];
            const css = [...doc.querySelectorAll('style')].map(s => s.textContent).join('\\n')
                + [...doc.querySelectorAll('[style]')].map(e => e.getAttribute('style')).join('\\n');
            const web = [...doc.querySelectorAll('a')].find(a => a.textContent.includes('Example website'));
            const table = doc.querySelector('table');
            const scroller = doc.querySelector('.terrace-docx-table-scroll');
            return {
                origin: self.origin,
                parentAccess: (() => { try { return parent.document ? 'readable' : 'empty'; } catch (e) { return e.name; } })(),
                url: location.protocol,
                csp: doc.querySelector('meta[http-equiv="Content-Security-Policy"]')?.content || '',
                dnsPrefetch: doc.querySelector('meta[http-equiv="x-dns-prefetch-control"]')?.content || '',
                heading: doc.querySelector('.docx p')?.textContent.trim(),
                headingSize: Math.max(...[doc.querySelector('.docx p'), ...doc.querySelectorAll('.docx p *')]
                    .map(el => parseFloat(getComputedStyle(el).fontSize))),
                cells: [...doc.querySelectorAll('table td')].map(td => td.textContent.trim()),
                images: imgs.map(img => [img.getAttribute('src')?.slice(0, 22) || null, img.naturalWidth]),
                links,
                linkStyle: [getComputedStyle(web).color, getComputedStyle(web).textDecorationLine],
                scripts: doc.querySelectorAll('script, iframe, object, embed, meta[http-equiv=refresh]').length,
                handlers: [...doc.querySelectorAll('*')].flatMap(el => [...el.attributes].map(a => a.name)).filter(n => n.startsWith('on')),
                remoteCss: /https?:/.test(css),
                pageWidth: doc.querySelector('section.docx').getBoundingClientRect().width,
                sectionOverflow: doc.querySelector('section.docx').scrollWidth - doc.querySelector('section.docx').clientWidth,
                tableScrollers: doc.querySelectorAll('.terrace-docx-table-scroll > table').length,
                tableOverflow: scroller.scrollWidth - scroller.clientWidth,
                scrollerPadding: parseFloat(getComputedStyle(scroller).paddingBottom),
                tableWidth: table.getBoundingClientRect().width,
                frameOverflow: doc.documentElement.scrollWidth - doc.documentElement.clientWidth,
                frameViewportWidth: innerWidth,
                textBox: (() => {
                    const box = doc.querySelector('foreignObject');
                    const rect = box?.getBoundingClientRect();
                    return [box?.textContent.trim() || null, Math.round(rect?.width || 0) > 100, Math.round(rect?.height || 0) > 20];
                })(),
                tracker: doc.documentElement.outerHTML.includes('tracker.invalid'),
                bookmarkText: doc.body.textContent.includes('Go to appendix') && Boolean(doc.getElementById('appendix')),
            };
        })()"""
        parent_inspect = """(() => {
            const frame = document.querySelector('#fp-body iframe.preview-docx-frame');
            const fpBody = document.querySelector('#fp-body');
            let contentDocument;
            try { contentDocument = frame.contentDocument === null ? 'null' : 'readable'; } catch (e) { contentDocument = e.name; }
            return {
                sandbox: frame.getAttribute('sandbox'),
                src: frame.getAttribute('src').slice(0, 5),
                contentDocument,
                pageOverflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
                bodyOverflow: fpBody.scrollWidth - fpBody.clientWidth,
                frameHeight: frame.getBoundingClientRect().height,
                frameWidth: frame.clientWidth,
                download: document.querySelector('#fp-download').getAttribute('href'),
                openNewHidden: document.querySelector('#fp-open-new').classList.contains('hidden'),
                copyPathHidden: document.querySelector('#fp-copy-path').classList.contains('hidden'),
                backdrop: getComputedStyle(document.querySelector('.preview-docx-wrap')).backgroundColor,
            };
        })()"""

        async def check_rendered(download_suffix, *, attachment=False):
            outer = await self.cdp.eval_js(parent_inspect)
            result = {**outer, **await frame_eval(frame_inspect)}
            self.assertEqual(result["copyPathHidden"], attachment, result)
            # The frame has an opaque origin: neither side can reach the other's document.
            self.assertEqual(result["sandbox"], "allow-popups allow-popups-to-escape-sandbox", result)
            self.assertEqual(result["src"], "blob:", result)
            self.assertEqual(result["contentDocument"], "null", result)
            self.assertEqual(result["origin"], "null", result)
            self.assertEqual(result["parentAccess"], "SecurityError", result)
            self.assertIn("default-src 'none'", result["csp"])
            self.assertIn("img-src data:", result["csp"])
            self.assertEqual(result["dnsPrefetch"], "off", result)
            self.assertEqual(result["heading"], "Quarterly Workshop Report", result)
            self.assertGreater(result["headingSize"], 18, result)
            self.assertEqual(result["cells"], ["Item", "Count", "Planes shipped", "42", "Chisels sharpened", "17"], result)
            self.assertEqual(result["images"][0], ["data:image/png;base64,", 200], result)
            self.assertTrue(all(src is None for src, _ in result["images"][1:]), result)
            self.assertEqual(result["links"]["Run script link"], [None, None, None], result)
            self.assertEqual(result["links"]["Data link"], [None, None, None], result)
            self.assertEqual(result["links"]["Example website"], ["https://example.com/report", "_blank", "noopener noreferrer"], result)
            # Bookmark links cannot navigate a blob: document in an opaque-origin frame, so they are plain text.
            self.assertEqual(result["links"]["Go to appendix"], [None, None, None], result)
            self.assertEqual(result["bookmarkText"], True, result)
            self.assertEqual(result["linkStyle"], ["rgb(5, 99, 193)", "underline"], result)
            self.assertEqual(result["textBox"], ["Text box note", True, True], result)
            self.assertFalse(result["tracker"], result)
            self.assertEqual(result["scripts"], 0, result)
            self.assertEqual(result["handlers"], [], result)
            self.assertFalse(result["remoteCss"], result)
            # The frame lays out at its own CSS width, not scaled by a device-scale mismatch.
            self.assertAlmostEqual(result["frameViewportWidth"], result["frameWidth"], delta=1, msg=result)
            self.assertLessEqual(result["frameOverflow"], 0, result)
            self.assertLessEqual(result["sectionOverflow"], 0, result)
            self.assertEqual(result["tableScrollers"], 1, result)
            self.assertGreater(result["scrollerPadding"], 0, result)
            self.assertLessEqual(result["pageOverflow"], 0, result)
            self.assertLessEqual(result["bodyOverflow"], 0, result)
            self.assertGreater(result["frameHeight"], 300, result)
            self.assertTrue(result["download"].endswith(download_suffix), result)
            self.assertTrue(result["openNewHidden"], result)
            if mobile:
                self.assertLessEqual(result["pageWidth"], width, result)
                # Tables shrink to the page on phones instead of scrolling sideways.
                self.assertLessEqual(result["tableOverflow"], 0, result)
            # The neutralised links are inert: clicking them runs nothing and leaves the frame in place.
            await frame_eval("""(() => {
                for (const a of document.querySelectorAll('a')) if (/Run script|Data link/.test(a.textContent)) a.click();
            })()""")
            await asyncio.sleep(0.2)
            self.assertIsNone(await self.cdp.eval_js("window.__docxPwned ?? null"))
            self.assertEqual(await frame_eval("location.protocol"), "blob:")
            # An in-document link scrolls the frame natively.
            await frame_eval("document.scrollingElement.scrollTop = 0")
            return result

        # 1. Workspace file from an assistant link.
        await self.cdp.eval_js("document.querySelectorAll('.role-assistant .file-ref-link')[0].click()")
        await wait_ready()
        light = await check_rendered("download=1")
        await save_shot("light")
        await self.choose_theme("dark", via_js=True)
        await wait_ready()
        dark = await check_rendered("download=1")
        self.assertNotEqual(dark["backdrop"], light["backdrop"])
        await save_shot("dark")
        blob_url = await self.cdp.eval_js("document.querySelector('#fp-body iframe.preview-docx-frame').src")
        await self.click("#modal-file-preview .modal-close", touch=mobile)
        await self.wait("!q('#modal-file-preview').checkVisibility()")
        self.assertEqual(await self.cdp.eval_js(
            f"fetch({json.dumps(blob_url)}).then(() => 'live', () => 'revoked')"
        ), "revoked")

        # 2. A damaged document falls back to the download view.
        await self.cdp.eval_js("document.querySelectorAll('.role-assistant .file-ref-link')[1].click()")
        await self.wait("q('#modal-file-preview').checkVisibility() && q('#fp-body .preview-state-box .download-btn')")
        self.assertIn("could not be displayed", await self.cdp.eval_js("document.querySelector('#fp-body .preview-state-box').textContent"))
        await self.click("#modal-file-preview .modal-close", touch=mobile)
        await self.wait("!q('#modal-file-preview').checkVisibility()")

        # 3. An archive that lies about its size stops at the inflate cap and falls back too.
        await self.cdp.eval_js("document.querySelectorAll('.role-assistant .file-ref-link')[2].click()")
        await self.wait("q('#modal-file-preview').checkVisibility() && q('#fp-body .preview-state-box .download-btn')")
        self.assertIn("could not be displayed", await self.cdp.eval_js("document.querySelector('#fp-body .preview-state-box').textContent"))
        await self.click("#modal-file-preview .modal-close", touch=mobile)
        await self.wait("!q('#modal-file-preview').checkVisibility()")

        # 4. A chat attachment opens in the same preview, read from the upload route.
        await self.click(".role-user .msg-att-file.is-previewable .msg-att-open", touch=mobile)
        await wait_ready()
        await check_rendered(f"/uploads/{attachment['id']}?download=1", attachment=True)
        await self.choose_theme("light", via_js=True)
        await wait_ready()
        await save_shot("attachment-light")
        await self.click("#modal-file-preview .modal-close", touch=mobile)
        await self.wait("!q('#modal-file-preview').checkVisibility()")

        urls = [url for _, url in self.cdp.network_requests]
        external = [u for u in urls if not u.startswith((self.browser_base, "data:", "blob:", "about:"))]
        self.assertEqual(external, [], f"External requests detected: {external}")
        self.assertTrue(any("/static/vendor/docx-preview/jszip.min.js" in u for u in urls), urls)
        self.assertTrue(any("/static/vendor/docx-preview/docx-preview.min.js" in u for u in urls), urls)
