"""Transcript rendering, unread markers, and scroll behavior."""

from __future__ import annotations

import asyncio
import base64
import json
import os
import sqlite3
import urllib.request
from contextlib import closing
from datetime import datetime, timedelta, timezone
from pathlib import Path

from tests import go_chrome_harness


# A Pi RPC fixture that accepts one native steer into its running turn.
# It holds the steer acknowledgement until the test creates the release file.
PI_STEER_CLI = """#!/bin/sh
if [ "$1" = --list-models ]; then
  printf 'fixture  model  16k  4k  no  no\\n'
  exit 0
fi
IFS= read -r state
IFS= read -r prompt
printf '%s\\n' '{"type":"response","id":"state","command":"get_state","success":true,"data":{"sessionId":"6844ec78-f427-4638-a339-f28e72455509"}}'
printf '%s\\n' '{"type":"response","id":"prompt","command":"prompt","success":true,"data":{"disposition":"started"}}'
printf '%s\\n' '{"type":"message_start","message":{"role":"assistant"}}'
printf '%s\\n' '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"Checking the first question."}}'
IFS= read -r steer
printf '%s\\n' "$steer" > "{root}/pi-steer.json"
for unused in $(seq 1 600); do
  test -f "{root}/pi-release" && break
  sleep 0.05
done
printf '%s\\n' '{"type":"response","id":"steer-1","command":"prompt","success":true,"data":{"disposition":"queued"}}'
printf '%s\\n' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Checking the first question."}],"stopReason":"stop"}}'
printf '%s\\n' '{"type":"message_start","message":{"role":"assistant"}}'
printf '%s\\n' '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"Answer to the steer."}}'
printf '%s\\n' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Answer to the steer."}],"stopReason":"stop","usage":{"input":17,"output":4}}}'
printf '%s\\n' '{"type":"agent_settled","aborted":false}'
IFS= read -r extra
exit 0
"""


# Each prompt continues one Pi turn. The first three segments have no final text.
PI_PROGRESS_CLI = """#!/usr/bin/env python3
import json, sys, time
from pathlib import Path
if '--list-models' in sys.argv:
    print('fixture  model  16k  4k  no  no')
    sys.exit()
def emit(kind, **fields):
    print(json.dumps(dict(type=kind, **fields)), flush=True)
def message(text, reason='toolUse', thinking=None):
    emit('message_start', message=dict(role='assistant'))
    content = [dict(type='text', text=text)]
    if thinking:
        content.insert(0, dict(type='thinking', thinking=thinking))
    emit('message_end', message=dict(role='assistant', content=content, stopReason=reason))
def tool(key):
    emit('tool_execution_start', toolCallId=key, toolName='read', args=dict(path='sample.md'))
    emit('tool_execution_end', toolCallId=key, toolName='read', result=dict(content=[dict(type='text', text='Tool payload')]))
def accept():
    request = json.loads(input())
    emit('response', id=request['id'], command='prompt', success=True, data=dict(disposition='queued'))
input()
input()
emit('response', id='state', command='get_state', success=True, data=dict(sessionId='6844ec78-f427-4638-a339-f28e72455509'))
emit('response', id='prompt', command='prompt', success=True, data=dict(disposition='started'))
message('I found **two** drafts.')
accept()
tool('read-a')
accept()
message('The dates differ.', thinking='Private trace')
tool('read-b')
message('The newer draft includes the appendix.')
accept()
release = Path(__file__).with_name('finish')
deadline = time.monotonic() + 120
while not release.exists():
    if time.monotonic() >= deadline:
        sys.exit('Timed out waiting for the reload check')
    time.sleep(0.05)
message('Checking the appendix.')
message('I kept the newer draft and its appendix.', 'stop')
emit('agent_settled', aborted=False)
sys.stdin.readline()
"""


class GoChromeTranscriptAndScrollTest(go_chrome_harness.GoChromeTest):
    async def test_codex_persistent_reply_wait_steer_and_stop(self):
        cli = self.root / "missing-codex"
        cli.write_text((Path(__file__).parent / "fixtures/codex_persistent.py").read_text())
        cli.chmod(0o700)
        cache = self.root / "home/.codex/models_cache.json"
        cache.parent.mkdir(exist_ok=True)
        cache.write_text(json.dumps({"models": [{"slug": "sample", "display_name": "Sample",
                                                "supported_reasoning_levels": [{"effort": "persistent"}]}]}))
        workspace = self.scan / "colors"
        workspace.mkdir()
        project = self.api("/api/projects", "POST", {
            "name": "Color guide", "workspace_path": str(workspace), "coordinator_driver": "codex",
            "coordinator_model": "sample", "coordinator_effort": "persistent",
        })
        tid = project["coordinator"]["id"]
        self.api(f"/api/projects/{project['project']['id']}", "PATCH", {"coordinator_running_mode": "queue"})
        await self.open(thread=tid)
        await self.fill("#composer-input", "Help me choose a color.")
        await self.click("#btn-send")
        waiting = """q('.is-streaming .work-trace-label')?.textContent === 'Waiting' &&
            q('#composer-input').getAttribute('data-placeholder') === 'Reply to continue…' && q('#btn-stop.is-waiting') &&
            !q('.is-streaming :is(.work-trace-shimmer, .work-trace-elapsed, .work-status-indicator, .activity-fold[open])')"""
        await self.wait(waiting)
        bubble = "document.querySelector('.is-streaming .msg-bubble').innerText"
        text = await self.cdp.eval_js(bubble)
        self.assertIn("Choose a color", text)
        self.assertEqual(text.count("Which shade?"), 1)
        self.assertNotIn("I'll check", text)
        await self.cdp.reload()
        await self.wait(f"q('#conn-dot.ok') && ({waiting})")
        self.assertEqual(await self.cdp.eval_js(bubble), text)
        await self.fill("#composer-input", "Sky")
        await self.click("#btn-send")
        await self.wait(f"({waiting}) && q('.is-streaming .msg-bubble')?.innerText.includes('Apply') && "
                        "q('.role-assistant:not(.is-streaming) .msg-hover-footer')")
        self.assertNotIn("Which shade?", await self.cdp.eval_js(bubble))
        rows = self.api(f"/api/threads/{tid}")["messages"]
        self.assertEqual([m["role"] for m in rows], ["user", "assistant", "user", "assistant"])
        self.assertIn("Open the palette", rows[1]["content"])
        self.assertIn("I'll check", rows[1]["work_trace"][0]["text"])
        self.assertTrue(rows[-1]["wait_started_ms"])
        for width, height, mobile in [(1280, 840, False), (390, 844, True)]:
            await self.cdp.set_viewport(width, height, mobile=mobile)
            for theme in ["light", "dark"]:
                await self.choose_theme(theme, via_js=True)
                await self.wait(waiting)
                await self.visible(".is-streaming .msg-bubble")
                if directory := os.environ.get("TERRACE_CAPTURE_WORK_TRACE_DIR"):
                    Path(directory).mkdir(parents=True, exist_ok=True)
                    shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
                    (Path(directory) / f"persistent-{width}-{theme}.png").write_bytes(base64.b64decode(shot["data"]))
        await self.click("#btn-stop", touch=True)
        await self.wait("!q('.is-streaming') && !q('#btn-stop').checkVisibility()")
        rows = self.api(f"/api/threads/{tid}")["messages"]
        self.assertEqual(rows[-1]["status"], "interrupted")
        self.assertIn("Apply", rows[-1]["content"])
        self.assertNotIn("wait_started_ms", rows[-1])

    async def test_transcript_text_contrast(self):
        """Measure public progress and the settled answer on their painted surfaces."""
        project = self.new_project("Field notes")
        tid = project["coordinator"]["id"]
        self.api(f"/api/projects/{project['project']['id']}", "PATCH", {"theme_color": "blue"})
        tools = [{"id": "guide", "name": "web_search", "status": "done",
                  "parameters": {"query": "https://example.org/trees"}, "output": "Maple"}]
        trace = [
            {"kind": "tool", "tool_id": "guide"},
            {"kind": "commentary", "text": (
                "### 树木观察记录\n\nChecking the **leaf** shape.\n\n"
                "1. Compare `maple` with the [guide](https://example.org).\n\n"
                "> 叶片边缘有锯齿。\n\n```text\nleaf = red\n```"
            )},
        ]
        now = datetime.now(timezone.utc)
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.execute(
                "INSERT INTO messages(id, thread_id, role, content, created_at) VALUES (?, ?, 'system', ?, ?)",
                ("msg_start", tid, "Notebook opened.", (now - timedelta(days=2)).isoformat()),
            )
            db.execute(
                "INSERT INTO messages(id, thread_id, role, author_label, content, tool_calls_json, "
                "work_trace_json, worked_ms, status, created_at) VALUES (?, ?, 'assistant', ?, ?, ?, ?, ?, 'done', ?)",
                ("msg_notes", tid, "Field assistant", "记录已更新。\n\n- Red maple `Acer rubrum`",
                 json.dumps(tools), json.dumps(trace), 12000, now.isoformat()),
            )
        for device, width, height in [("desktop", 1280, 960), ("phone", 390, 844)]:
            await self.open(width, height, mobile=device == "phone", thread=tid)
            if device == "phone":
                await self.cdp.eval_js("TerraceI18n.setLang('zh')")
                await self.cdp.reload()
            await self.wait("q('.activity-fold') && document.documentElement.dataset.projectAccent === 'blue'")
            await self.click(".activity-fold > summary", touch=device == "phone")
            # Only the lazy-loaded tool call has a name. Wait for it to replace the placeholder group.
            await self.wait("q('.work-tool-label')?.textContent.toLowerCase() === TerraceI18n.t('work.action.web')")
            await self.click(".work-tool-group > summary", touch=device == "phone")
            await self.click(".tool-card > summary", touch=device == "phone")
            await self.visible(".tool-body")
            for theme in ("light", "dark"):
                with self.subTest(device=device, theme=theme):
                    await self.choose_theme(theme, via_js=True)
                    await self.cdp.eval_js("document.querySelector('.tool-card summary').focus({preventScroll:true})")
                    await self.wait("getComputedStyle(q('.role-assistant .msg-hover-footer')).opacity === '1'")
                    # The background switches immediately, but some controls transition their text color.
                    await self.wait("!q('.role-assistant').getAnimations({subtree:true}).some(a => a instanceof CSSTransition)")
                    samples = await self.cdp.eval_js("""(() => {
                        // Paint a text pixel and a background pixel. Work outwards so each
                        // ancestor's opacity applies to its entire group, including children.
                        const ctx = document.createElement('canvas').getContext('2d', {willReadFrequently:true});
                        function luminance(rgb) {
                            const [r,g,b] = rgb.map(v => v / 255).map(v =>
                                v <= .04045 ? v / 12.92 : ((v + .055) / 1.055) ** 2.4);
                            return .2126*r + .7152*g + .0722*b;
                        }
                        function sample(selector) {
                            const [query, pseudo] = selector.split('::');
                            const el = document.querySelector(query);
                            if (!el?.checkVisibility()) throw Error(selector);
                            const style = getComputedStyle(el, pseudo ? '::' + pseudo : null);
                            ctx.reset();
                            ctx.fillStyle = style.color;
                            const token = {
                                '.work-trace-commentary a': '--project-accent', '.tool-state.done': '--green',
                                // Touch input can leave the summary hovered after expanding it.
                                '.work-trace-label': el.closest('summary:hover') ? '--text' : '--text-muted',
                            }[selector];
                            if (token) {
                                const actual = ctx.fillStyle;
                                ctx.fillStyle = style.getPropertyValue(token);
                                if (ctx.fillStyle !== actual) throw Error(selector + ' lost ' + token);
                            }
                            ctx.fillRect(0, 0, 1, 1);
                            for (let node = el; node; node = node.parentElement) {
                                const layer = getComputedStyle(node);
                                ctx.globalCompositeOperation = 'destination-over';
                                ctx.fillStyle = layer.backgroundColor;
                                ctx.fillRect(0, 0, 2, 1);
                                ctx.globalCompositeOperation = 'destination-in';
                                ctx.fillStyle = 'rgba(0,0,0,' + layer.opacity + ')';
                                ctx.fillRect(0, 0, 2, 1);
                            }
                            const pixels = Array.from(ctx.getImageData(0, 0, 2, 1).data);
                            if (pixels[7] !== 255) throw Error('Missing backdrop for ' + selector);
                            const a = luminance(pixels.slice(0, 3)), b = luminance(pixels.slice(4, 7));
                            return [selector, {color: style.color, weight: style.fontWeight,
                                contrast: (Math.max(a,b) + .05) / (Math.min(a,b) + .05)}];
                        }
                        return Object.fromEntries([
                            '.tool-preview', '.tool-body', '.tool-state.done', '.work-trace-label',
                            '.work-tool-label', '.role-assistant .msg-rel-time', '.msg-hover-author',
                            '.date-divider-label', '.role-system .msg-meta', '.copy-code-btn',
                            '.role-assistant .msg-bubble p', '.msg-bubble li::marker', '.msg-bubble li code',
                            ...['p', 'strong', 'h3', 'li', 'li::marker', 'li code', 'pre code', 'blockquote', 'a']
                                .map(s => '.work-trace-commentary ' + s),
                        ].map(sample));
                    })()""")
                    if folder := os.environ.get("TERRACE_CAPTURE_CONTRAST_DIR"):
                        stem = Path(folder) / f"{device}-{theme}"
                        stem.with_suffix(".json").write_text(json.dumps(samples, indent=2))
                        shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
                        stem.with_suffix(".png").write_bytes(base64.b64decode(shot["data"]))
                    self.assertEqual({}, {s: v["contrast"] for s, v in samples.items() if v["contrast"] < 4.5})
                    body = samples[".role-assistant .msg-bubble p"]
                    for selector in ("p", "strong", "li", "li code", "pre code", "h3"):
                        self.assertEqual(samples[".work-trace-commentary " + selector]["color"], body["color"], selector)
                    self.assertGreater(int(samples[".work-trace-commentary h3"]["weight"]), int(body["weight"]))
                    for selector in (".tool-preview", ".msg-hover-author"):
                        self.assertLess(samples[selector]["contrast"], body["contrast"], selector)

    async def test_steer_progress_survives_multiple_splits_and_reload(self):
        pi = self.root / "missing-pi"
        pi.write_text(PI_PROGRESS_CLI)
        pi.chmod(0o700)
        workspace = self.scan / "drafts"
        workspace.mkdir()
        project = self.api("/api/projects", "POST", {
            "name": "Draft review", "workspace_path": str(workspace), "coordinator_driver": "pi",
        })
        tid = project["coordinator"]["id"]
        other = self.new_project("Planning")["coordinator"]["id"]
        await self.open(1440, 1000, thread=tid)
        prompts = ["Compare the drafts.", "Check the first date.", "Check both dates.", "Keep the newer one."]
        for prompt, ready in zip(prompts, [
            "q('.is-streaming .work-trace-commentary strong')",
            "q('.is-streaming .work-tool-group:not(.is-running)')",
            "document.querySelectorAll('.is-streaming .work-trace-commentary').length === 2",
            "document.querySelectorAll('#message-list .role-assistant').length === 4 && q('.is-streaming')",
        ]):
            await self.fill("#composer-input", prompt)
            await self.click("#btn-send")
            if prompt != prompts[-1]:
                await self.wait("q('.is-streaming .activity-fold')")
                await self.cdp.eval_js("""(() => {
                    const fold = document.querySelector('.is-streaming .activity-fold');
                    if (!fold.open) fold.querySelector('summary').click();
                })()""")
            await self.wait(f"({ready}) && !q('#message-list [data-optimistic]') && !q('#btn-send').disabled")

        async def capture(name):
            if directory := os.environ.get("TERRACE_CAPTURE_WORK_TRACE_DIR"):
                Path(directory).mkdir(parents=True, exist_ok=True)
                shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
                (Path(directory) / name).write_bytes(base64.b64decode(shot["data"]))

        rows = """[...document.querySelectorAll('#message-list .msg-wrap')].map(row =>
            [...row.querySelectorAll('.work-trace-commentary, .msg-bubble')].filter(el => el.checkVisibility())
              .map(el => el.textContent.trim()))"""
        expected = [[prompts[0]], ["I found two drafts."], [prompts[1]], [], [prompts[2]],
                    ["The dates differ.", "The newer draft includes the appendix."], [prompts[3]], []]
        await capture("desktop-pending.png")
        self.assertEqual(await self.cdp.eval_js(rows), expected)
        self.assertTrue(await self.cdp.eval_js("""[...document.querySelectorAll('.role-assistant')].slice(0,3)
            .every(row => !row.querySelector('.msg-bubble, details[open]') &&
                !/Tool payload|Private trace/.test(row.innerText))"""))
        summary = "document.querySelector('.role-assistant .activity-fold').innerText"
        self.assertIn("Activity", await self.cdp.eval_js(summary))
        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && q('#message-list .is-streaming') && !q('#app').dataset.projectLoad")
        self.assertEqual(await self.cdp.eval_js(rows), expected)
        (self.root / "finish").touch()
        expected[-1] = ["I kept the newer draft and its appendix."]
        await self.wait("!q('.is-streaming') && q('.role-assistant .msg-bubble')")
        self.assertEqual(await self.cdp.eval_js(rows), expected)
        stored = self.api(f"/api/threads/{tid}")["messages"]
        self.assertEqual([m["content"] for m in stored if m["role"] == "assistant"], ["", "", "", expected[-1][0]])
        self.assertIn("thinking", [item["kind"] for item in stored[5]["work_trace"]])
        await self.cdp.eval_js(f"location.hash = '#thread/{other}'")
        await self.wait("!q('#message-list .msg-wrap')")
        await self.cdp.eval_js(f"location.hash = '#thread/{tid}'")
        await self.wait("q('#message-list .role-assistant .msg-bubble')")
        self.assertEqual(await self.cdp.eval_js(rows), expected)
        await self.cdp.set_viewport(820, 1180, mobile=True)
        await self.choose_theme("dark", via_js=True)
        await self.cdp.eval_js("window.TerraceI18n.setLang('zh')")
        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && q('.role-assistant .msg-bubble')")
        self.assertEqual(await self.cdp.eval_js(rows), expected)
        self.assertIn("活动记录", await self.cdp.eval_js(summary))
        await capture("ipad-dark.png")
        await self.click(".role-assistant .activity-fold > summary", touch=True)
        await self.click(".work-tool-group > summary", touch=True)
        await self.wait("q('.tool-card')")
        self.assertEqual(await self.cdp.eval_js(rows), expected)
        await self.click(".role-assistant:has(> .work-trace-body) .activity-fold > summary", touch=True)
        await self.wait("q('.activity-fold[open] .work-trace-thinking')")
        self.assertEqual(await self.cdp.eval_js(rows), expected)

    async def test_refresh_drops_yesterdays_stream_after_it_leaves_the_latest_page(self):
        tid = self.new_project("Archive")["coordinator"]["id"]
        await self.cdp.send("Emulation.setTimezoneOverride", {"timezoneId": "UTC"})
        now = datetime.now(timezone.utc)
        yesterday = (now - timedelta(days=1)).isoformat().replace("+00:00", "Z")
        today = now.isoformat().replace("+00:00", "Z")
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.execute("INSERT INTO messages(id, thread_id, role, content, status, created_at) "
                       "VALUES ('old_reply', ?, 'assistant', '', 'streaming', ?)", (tid, yesterday))
            db.execute("UPDATE threads SET status='running' WHERE id=?", (tid,))
        await self.open(thread=tid)
        await self.wait("q('[data-msg-id=old_reply].is-streaming .work-live-status')")
        # Miss the settlement and more than a page of messages from another client.
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.execute("UPDATE messages SET status='interrupted' WHERE id='old_reply'")
            db.execute("UPDATE threads SET status='idle' WHERE id=?", (tid,))
            db.executemany("INSERT INTO messages(id, thread_id, role, content, status, created_at) "
                           "VALUES (?, ?, 'user', ?, 'done', ?)",
                           [(f"note_{i}", tid, f"Note {i}", today) for i in range(41)])
        path = f"/api/threads/{tid}"
        page = self.api(path)
        self.assertEqual(page["previous_message_id"], "note_0")
        expected = [m["id"] for m in page["messages"]]
        await self.cdp.eval_js(f"""(async () => {{
            const {{selectThread}} = await import('./static/app/navigation.js');
            await selectThread('{tid}', {{refresh: true}});
        }})()""")
        inspect = f"""(async () => {{
            const {{state}} = await import('./static/app/state.js');
            const list = document.querySelector('#message-list');
            return [state.messagesByThread['{tid}'].map(m => m.id),
                    [...list.querySelectorAll('.msg-wrap')].map(el => el.dataset.msgId),
                    list.querySelectorAll('.is-streaming, .work-live-status').length,
                    /Yesterday|Thinking/.test(list.innerText)];
        }})()"""
        self.assertEqual(await self.cdp.eval_js(inspect), [expected, expected, 0, False])

        # Exercise a warm boot with a stale entry in the separate message cache.
        await self.wait(f"JSON.parse(localStorage.terrace_boot_snapshot_v1 || '{{}}').activeThreadId === '{tid}'")
        await self.cdp.eval_js(f"""(() => {{
            const key = 'terrace_cache_{tid}';
            const cache = JSON.parse(localStorage.getItem(key));
            cache.messages.push({{id:'old_reply', role:'assistant', status:'streaming', created_at:'{yesterday}'}});
            localStorage.setItem(key, JSON.stringify(cache));
        }})()""")
        await self.cdp.reload()
        await self.wait(f"q('#conn-dot.ok') && q('[data-msg-id=note_40]') && "
                        f"!localStorage.getItem('terrace_cache_{tid}').includes('old_reply')")
        self.assertEqual(await self.cdp.eval_js(inspect), [expected, expected, 0, False])

        # A replay can deliver text before revealing that it belongs to an older page.
        provisional = await self.cdp.eval_js(f"""(async () => {{
            const {{state}} = await import('./static/app/state.js');
            const emit = (type, fields) => state.ws.onmessage({{data: JSON.stringify({{
                type, data: {{project_id: state.activeProjectId, thread_id: '{tid}', ...fields}}
            }})}});
            emit('message.delta', {{message_id:'old_reply', delta:'Archived text'}});
            const visible = !!document.querySelector('[data-msg-id=old_reply].is-streaming');
            emit('message.created', {{message: {{id:'old_reply', role:'assistant',
                status:'streaming', created_at:'{yesterday}'}}}});
            return visible;
        }})()""")
        self.assertTrue(provisional)
        self.assertEqual(await self.cdp.eval_js(inspect), [expected, expected, 0, False])

    async def test_new_turn_recovers_empty_steer_when_settlement_is_missed(self):
        tid = self.new_project("Survey")["coordinator"]["id"]
        path = f"/api/threads/{tid}"
        await self.open(390, 844, mobile=True, thread=tid)
        self.set_reply("", hold=True, stream=True)
        try:
            self.api(path + "/messages", "POST", {"content": "Check the map"})
            await self.wait("q('#message-list .is-streaming > .work-live-status')")
            # Consume the sequence numbers, but lose the settlement and idle
            # transition. The next turn must recover without a reconnect.
            await self.cdp.eval_js("""(async () => {
                const {state} = await import('./static/app/state.js');
                const receive = state.ws.onmessage;
                state.ws.onmessage = event => {
                    if (event.data === 'pong') return receive(event);
                    const frame = JSON.parse(event.data);
                    if (frame.type === 'message.done' ||
                        (frame.type === 'thread.updated' && frame.data.thread.status === 'idle')) {
                        frame.type = 'ignored';
                    }
                    if (frame.type === 'message.created' && frame.data.message.role === 'assistant') {
                        state.ws.onmessage = receive;
                    }
                    receive({data: JSON.stringify(frame)});
                };
            })()""")
            async with self.websocket() as ws:
                self.api(path + "/messages", "POST", {"content": "Check the legend first", "mode": "steer"})
                done = (await self.event(ws, "message.done", lambda d: d["thread_id"] == tid))["message"]
                self.assertEqual((done["status"], done["content"], done["tool_calls"]), ("interrupted", "", []))
                live = (await self.event(ws, "message.created", lambda d: (
                    d["thread_id"] == tid and d["message"]["role"] == "assistant")))["message"]
            await self.wait(f"q('[data-msg-id={live['id']}].is-streaming') && !q('#app').dataset.projectLoad")
            page = self.api(path)
            self.assertEqual([m["status"] for m in page["messages"] if m["role"] == "assistant"],
                             ["interrupted", "streaming"])
            self.assertEqual(await self.cdp.eval_js("""Array.from(
                document.querySelectorAll('#message-list .role-assistant'), el => el.dataset.msgId)"""), [live["id"]])
        finally:
            (self.root / "release").touch()
        await self.wait("!q('#message-list .is-streaming')")

    async def test_missing_yesterday_row_is_patched_before_today(self):
        tid = self.new_project("Daily notes")["coordinator"]["id"]
        await self.cdp.send("Emulation.setTimezoneOverride", {"timezoneId": "UTC"})
        await self.open(thread=tid)
        order = await self.cdp.eval_js("""(async () => {
            const {state, conversationPanes} = await import('./static/app/state.js');
            const {renderMessages, updateStreamingMessageDom} = await import('./static/app/timeline.js');
            const pane = conversationPanes.coordinator, tid = pane.activeThreadId;
            const now = Date.now();
            const row = (id, days) => ({id, thread_id: tid, role: 'assistant', status: 'done',
                content: id, tool_calls: [], created_at: new Date(now - days * 86400000).toISOString()});
            const rows = state.messagesByThread[tid] = [row('first', 2), row('latest', 0)];
            renderMessages(pane);
            const list = pane.el('message-list');
            const order = () => [...list.children].map(el => el.dataset.msgId || el.innerText);
            const before = order();
            rows.splice(1, 0, row('middle', 1));
            updateStreamingMessageDom(tid, 'middle');
            return [before, order()];
        })()""")
        self.assertEqual(order, [["first", "Today", "latest"], ["first", "Yesterday", "middle", "Today", "latest"]])

    async def test_replayed_empty_splits_cannot_follow_the_current_turn(self):
        tid = self.new_project("Field notes")["coordinator"]["id"]
        await self.cdp.send("Emulation.setTimezoneOverride", {"timezoneId": "UTC"})
        today = datetime.now(timezone.utc).replace(hour=0, minute=0, second=0, microsecond=0)
        rows = []
        for i, day in enumerate((today - timedelta(days=1), today)):
            rows.extend([(f"input_{i}", "user", "Change direction", "done", day),
                         (f"reply_{i}", "assistant", "", "interrupted", day + timedelta(microseconds=1))])
        rows.extend((f"note_{i}", "user", f"Note {i}", "done", today + timedelta(microseconds=2)) for i in range(40))
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.executemany("INSERT INTO messages(id,thread_id,role,content,status,created_at) VALUES(?,?,?,?,?,?)",
                           [(key, tid, role, content, status, stamp.strftime("%Y-%m-%dT%H:%M:%S.%fZ"))
                            for key, role, content, status, stamp in rows])
        await self.open(thread=tid)
        await self.wait("q('[data-msg-id=note_39]') && q('#conn-dot.ok')")
        self.set_reply("", hold=True, stream=True)
        try:
            self.api(f"/api/threads/{tid}/messages", "POST", {"content": "New entry"})
            await self.wait("q('#message-list .is-streaming > .work-live-status')")
            page = self.api(f"/api/threads/{tid}")
            current = page["messages"][-1]["id"]
            self.assertEqual([m["id"] for m in page["messages"] if m["status"] == "streaming"], [current])
            # Reconnect replay can overlap a more recent HTTP page. The input,
            # moved live row and settlement all precede the loaded cursor.
            result = await self.cdp.eval_js(f"""(async () => {{
                const {{state}} = await import('./static/app/state.js');
                const tid = '{tid}', list = document.querySelector('#message-list');
                const emit = (type, message, after_id) => state.ws.onmessage({{data: JSON.stringify({{
                    type: 'message.' + type, data: {{project_id:state.activeProjectId, thread_id:tid, message, after_id}}
                }})}});
                const {{messages}} = await (await fetch('/api/threads/' + tid + '/messages?before=note_0')).json();
                for (let i = 0; i < messages.length; i += 2) {{
                    const input = messages[i], reply = messages[i+1];
                    emit('created', input);
                    emit('split', {{...reply, status:'streaming'}}, input.id);
                    emit('done', reply);
                }}
                return [messages.map(m => m.status),
                        [...list.querySelectorAll('.is-streaming, .date-divider')].map(el => el.dataset.msgId || el.innerText),
                        state.messagesByThread[tid].filter(m => m.status === 'streaming').map(m => m.id),
                        list.querySelectorAll('.work-trace-elapsed[data-started-at]').length];
            }})()""")
            self.assertEqual(result, [["done", "interrupted"] * 2, [current], [current], 1])
        finally:
            (self.root / "release").touch()
        await self.wait("!q('#message-list .is-streaming')")

    async def test_reconnect_clears_streams_cached_in_another_project(self):
        tid = self.new_project("First notebook")["coordinator"]["id"]
        other = self.new_project("Second notebook")["project"]["id"]
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.executemany("INSERT INTO messages(id, thread_id, role, content, status, created_at) "
                           "VALUES (?, ?, 'assistant', ?, ?, ?)", [
                               ("saved", tid, "Saved note", "done", "2026-01-02T03:04:01Z"),
                               ("draft", tid, "Draft note", "streaming", "2026-01-02T03:04:02Z"),
                           ])
            db.execute("UPDATE threads SET status='running' WHERE id=?", (tid,))
        await self.open(thread=tid)
        await self.wait("q('[data-msg-id=draft].is-streaming')")
        result = await self.cdp.eval_js(f"""(async () => {{
            const {{state}} = await import('./static/app/state.js');
            const {{loadProject}} = await import('./static/app/data.js');
            const {{refreshWsSnapshot}} = await import('./static/app/ws.js');
            const cached = () => state.messagesByThread['{tid}'].map(m => m.id);
            await loadProject('{other}');
            const before = cached();
            await refreshWsSnapshot();
            return [state.activeProjectId, before, cached()];
        }})()""")
        self.assertEqual(result, [other, ["saved", "draft"], ["saved"]])

    async def test_mounted_waiting_user_keeps_stream_while_confirming_activity(self):
        tid = self.new_project("Draft review")["coordinator"]["id"]
        await self.open(thread=tid)
        self.set_reply("May I send", hold=True, stream=True)
        try:
            self.api(f"/api/threads/{tid}/messages", "POST", {"content": "Check the draft"})
            await self.wait("q('#message-list .is-streaming .msg-bubble')?.textContent === 'May I send'")
            # Simulate an older publisher omitting is_running. Deliver a delta
            # in the same task, before the confirming GET can resolve.
            observed = await self.cdp.eval_js("""(async () => {
                const {state, conversationPanes} = await import('./static/app/state.js');
                const pane = conversationPanes.coordinator, tid = pane.activeThreadId;
                const thread = {...state.threads.find(t => t.id === tid), status: 'waiting_user'};
                delete thread.is_running;
                const live = state.messagesByThread[tid].find(m => m.status === 'streaming');
                const history = state.historyByThread[tid];
                const emit = (type, data) => state.ws.onmessage({data: JSON.stringify({type, data})});
                emit('thread.updated', {project_id: thread.project_id, thread});
                emit('message.delta', {thread_id: tid, message_id: live.id, delta: ' this?'});
                const bubble = () => document.querySelector('#message-list .is-streaming .msg-bubble')?.textContent;
                const before = [pane.loadPhase, state.loadedThreads.has(tid), state.historyByThread[tid] === history,
                                state.messagesByThread[tid].includes(live), bubble()];
                emit('message.updated', {thread_id: tid, message: live});
                return [...before, bubble()];
            })()""")
            self.assertEqual(observed, ["refreshing", True, True, True, "May I send this?", "May I send this?"])
            await self.wait("!q('#app').dataset.projectLoad && "
                            "q('#message-list .is-streaming .msg-bubble')?.textContent === 'May I send this?'")
        finally:
            (self.root / "release").touch()
        await self.wait("!q('#message-list .is-streaming')")

    async def test_live_turn_started_during_refresh_survives_and_recovers_missed_done(self):
        tid = self.new_project("Live notes")["coordinator"]["id"]
        await self.open(thread=tid)
        self.set_reply("Final note.", hold=True)
        await self.cdp.eval_js(f"""(async () => {{
            const {{state}} = await import('./static/app/state.js');
            const {{selectThread}} = await import('./static/app/navigation.js');
            const {{refreshWsSnapshot}} = await import('./static/app/ws.js');
            window.holdSnapshot = reconnect => {{
                window.releaseSnapshot = null;
                const fetch = window.fetch;
                window.fetch = async (...args) => {{
                    const response = await fetch(...args);
                    if (new URL(response.url).pathname === '/api/threads/{tid}') {{
                        window.fetch = fetch;
                        await new Promise(resolve => window.releaseSnapshot = resolve);
                    }}
                    return response;
                }};
                window.refresh = reconnect ? refreshWsSnapshot() : selectThread('{tid}', {{refresh: true}});
            }};
            window.holdSnapshot(false);
            // Consume the sequence number but lose the message payload.
            const receive = state.ws.onmessage;
            state.ws.onmessage = event => {{
                if (!event.data.includes('message.done')) return receive(event);
                const frame = JSON.parse(event.data);
                if (frame.type === 'message.done') frame.type = 'ignored';
                return receive({{data: JSON.stringify(frame)}});
            }};
        }})()""")
        await self.wait("window.releaseSnapshot")
        try:
            self.api(f"/api/threads/{tid}/messages", "POST", {"content": "Start a note"})
            live = "document.querySelector('#message-list .is-streaming .msg-bubble')?.textContent"
            await self.wait(f"{live} === 'Live fixture is streaming.'")
            await self.cdp.eval_js("window.releaseSnapshot(); window.refresh")
            self.assertEqual(await self.cdp.eval_js(live), "Live fixture is streaming.")
            # Reconnecting during this turn must keep it visible until revalidation finishes.
            await self.cdp.eval_js("window.holdSnapshot(true)")
            await self.wait("window.releaseSnapshot")
            self.assertEqual(await self.cdp.eval_js(live), "Live fixture is streaming.")
            await self.cdp.eval_js("window.releaseSnapshot(); window.refresh")
            self.assertEqual(await self.cdp.eval_js(live), "Live fixture is streaming.")
        finally:
            (self.root / "release").touch()
        await self.wait("!q('#message-list .is-streaming') && q('#message-list').innerText.includes('Final note.')")

    async def test_steer_reconnect_snapshot_arrives_after_settlement(self):
        pi = self.root / "missing-pi"
        pi.write_text(PI_STEER_CLI.replace("{root}", str(self.root)))
        pi.chmod(0o700)
        workspace = self.scan / "reconnect"
        workspace.mkdir()
        project = self.api("/api/projects", "POST", {
            "name": "Reconnect", "workspace_path": str(workspace), "coordinator_driver": "pi",
        })
        tid = project["coordinator"]["id"]
        path = f"/api/threads/{tid}"
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": """
            window.WebSocket = class extends WebSocket {
                constructor(url) {
                    const target = new URL(url);
                    if (window.socket) target.searchParams.set('epoch', 'expired-fixture-epoch');
                    super(target);
                    window.socket = this;
                }
            };
        """})
        await self.open(thread=tid)
        self.api(path + "/messages", "POST", {"content": "First question"})
        await self.wait("q('.is-streaming .msg-bubble')?.textContent.includes('Checking the first question.')")
        # Only the reconnect snapshot can supply this row. Hold it while the
        # new socket delivers the split and the final reply.
        with closing(sqlite3.connect(self.data / "projects.db")) as database, database:
            database.execute(
                "INSERT INTO messages(id, thread_id, role, content, created_at) VALUES (?, ?, ?, ?, ?)",
                ("msg_remote", tid, "user", "Another question", datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")),
            )
        await self.cdp.eval_js(f"""(() => {{
            const fetch = window.fetch.bind(window);
            window.fetch = async (...args) => {{
                const response = await fetch(...args);
                if (new URL(response.url).pathname === {json.dumps(path)}) {{
                    window.fetch = fetch;
                    await new Promise(resolve => window.releaseSnapshot = resolve);
                }}
                return response;
            }};
            window.socket.close();
        }})()""")
        await self.wait("window.releaseSnapshot && q('#conn-dot.ok')")
        (self.root / "pi-release").touch()
        self.api(path + "/messages", "POST", {"content": "Second question"})
        await self.wait("q('#message-list').innerText.includes('Answer to the steer.') && !q('.is-streaming')")
        self.assertFalse(await self.cdp.eval_js("document.body.innerText.includes('Another question')"))
        await self.cdp.eval_js("window.releaseSnapshot()")
        await self.wait("q('#message-list [data-msg-id=msg_remote]')")
        expected = self.api(path)["messages"]
        self.assertEqual(await self.cdp.eval_js("""[...document.querySelectorAll('#message-list .msg-wrap')]
            .map(row => [row.dataset.msgId, row.querySelector('.msg-bubble')?.textContent.trim()])"""),
            [[m["id"], m["content"].strip()] for m in expected])

    async def test_steer_reconnect_missing_create_ignores_browser_clock(self):
        tid = self.new_project("Drafts")["coordinator"]["id"]
        rows = [
            ("first", "user", 1), ("before", "assistant", 2), ("remote", "user", 3),
            ("input", "user", 4), ("middle", "assistant", 5), ("another", "user", 6),
            ("second", "user", 7), ("live", "assistant", 8), ("queued", "user", 9),
            ("next", "assistant", 10),
        ]
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.executemany("INSERT INTO messages(id,thread_id,role,content,status,created_at) VALUES(?,?,?,?,?,?)",
                           [(key, tid, role, key, "streaming" if key == "next" else "done",
                             f"2026-01-02T03:04:05.{us:06d}Z") for key, role, us in rows])
            db.execute("UPDATE threads SET status='running' WHERE id=?", (tid,))
        await self.open(thread=tid)
        await self.wait("q('#message-list [data-msg-id=next]')")
        # Replay two splits during a refresh. Only the stale response supplies
        # remote and another. The next refresh reads the actual server page.
        await self.cdp.eval_js("""(async () => {
          const {state} = await import('./static/app/state.js');
          const {selectThread} = await import('./static/app/navigation.js');
          const tid = state.threads.find(t => t.role === 'coordinator').id;
          const thread = state.threads.find(t => t.id === tid);
          const m = Object.fromEntries(state.messagesByThread[tid].map(row => [row.id, row]));
          const original = {...m.before, id:'live', status:'streaming'};
          const emit = (type, fields) => state.ws.onmessage({data:JSON.stringify({
            type:'message.' + type, data:{project_id:thread.project_id, thread_id:tid, ...fields}
          })});
          const inspect = () => {
            const cache = state.messagesByThread[tid];
            const dom = [...document.querySelectorAll('#message-list .msg-wrap')].filter(el => el.checkVisibility());
            return [dom.map(el => el.dataset.msgId), cache.map(row => row.id),
                    dom.find(el => el.dataset.msgId === 'next')?.querySelector('.msg-bubble')?.innerText.trim(),
                    cache.find(row => row.id === 'next')?.content];
          };
          window.replay = async (skew, replace) => {
            state.messagesByThread[tid] = [m.first, original, {...m.remote, id:'deleted'}];
            const realFetch = window.fetch, RealDate = Date;
            window.fetch = (url, ...args) => {
              if (new URL(url, location.href).pathname !== '/api/threads/' + tid) return realFetch(url, ...args);
              window.fetch = realFetch;
              for (const [before, input, live] of [[m.before, m.input, m.middle], [m.middle, m.second, m.live]]) {
                emit('created', {message:input});
                emit('split', {before, after_id:input.id, message:{...live, id:'live', content:'', status:'streaming'}});
              }
              emit('done', {message:m.live});
              emit('created', {message:m.queued});
              window.Date = class extends RealDate {
                constructor(...args) { super(...(args.length ? args : [RealDate.parse(m.next.created_at) + skew])); }
              };
              try {
                emit('delta', {message_id:'next', delta:'next', content_bytes:4});
                if (replace) emit('replace', {message_id:'next', content:'next reply'});
              } finally { window.Date = RealDate; }
              return Response.json({thread, messages:[m.first, original, m.remote, m.another]});
            };
            await selectThread(tid, {refresh:true});
            const stale = inspect();
            await selectThread(tid, {refresh:true});
            return [stale, inspect(), state.messagesByThread[tid].find(row => row.id === 'next')?.created_at];
          };
        })()""")
        ids = [key for key, _, _ in rows]
        for skew in (-60000, 120000):
            for replace in (False, True):
                with self.subTest(skew=skew, replace=replace):
                    text = "next reply" if replace else "next"
                    expected = [ids, ids, text, text]
                    actual = await self.cdp.eval_js(f"replay({skew}, {json.dumps(replace)})")
                    self.assertEqual(actual, [expected, expected, "2026-01-02T03:04:05.000010Z"])

    async def test_native_steer_reply_renders_below_its_question(self):
        # A steer accepted by the running turn used to land after the turn's
        # assistant row, so the answer rendered above the question it answered.
        fake_pi = self.root / "missing-pi"
        fake_pi.write_text(PI_STEER_CLI.replace("{root}", str(self.root)))
        fake_pi.chmod(0o700)
        workspace = self.scan / "steer-order"
        workspace.mkdir()
        project = self.api("/api/projects", "POST", {
            "name": "Steer order", "workspace_path": str(workspace), "coordinator_driver": "pi",
        })
        tid = project["coordinator"]["id"]
        await self.open(1440, 900, thread=tid)
        await self.fill("#composer-input", "First question")
        await self.click("#btn-send")
        await self.wait("q('.msg-wrap.is-streaming .msg-bubble')?.textContent.includes('Checking the first question.')")
        await self.fill("#composer-input", "Second question")
        await self.click("#btn-send")
        await self.wait_for_path(self.server, (self.root / "pi-steer.json").exists)
        self.assertIn("Second question", (self.root / "pi-steer.json").read_text())
        (self.root / "pi-release").touch()

        rows_js = """[...document.querySelectorAll('#message-list .msg-wrap')].map(wrap => [
            [...wrap.classList].find(name => name.startsWith('role-')),
            wrap.querySelector('.msg-bubble')?.textContent.trim() || '',
        ])"""
        want = [
            ["role-user", "First question"],
            ["role-assistant", "Checking the first question."],
            ["role-user", "Second question"],
            ["role-assistant", "Answer to the steer."],
        ]
        expected = json.dumps(json.dumps(want, separators=(",", ":")))
        try:
            await self.wait(f"!q('.msg-wrap.is-streaming') && JSON.stringify({rows_js}) === {expected}")
        finally:
            rows = await self.cdp.eval_js(rows_js)
        self.assertEqual(rows, want)
        self.assertEqual(self.api(f"/api/threads/{tid}")["queue"], [])
        await self.cdp.reload()
        await self.wait(f"q('#conn-dot.ok') && JSON.stringify({rows_js}) === {expected}")

    async def test_desktop_coordinator_replies_stay_visible_after_sending(self):
        await self.check_coordinator_replies_stay_visible(1440, 900, mobile=False)

    async def test_mobile_coordinator_replies_stay_visible_after_sending(self):
        await self.check_coordinator_replies_stay_visible(390, 844, mobile=True)

    async def check_coordinator_replies_stay_visible(self, width, height, *, mobile):
        project = self.new_project("Coordinator history")
        tid = project["coordinator"]["id"]
        history = [
            ("msg_prompt", "user", "Review the release."),
            ("msg_report_one", "worker_report", "First raw worker update."),
            ("msg_reply_one", "assistant", "The release notes are ready."),
            ("msg_report_two", "worker_report", "Second raw worker update."),
            ("msg_reply_two", "assistant", "The build passed verification."),
        ]
        start = datetime.now(timezone.utc) - timedelta(minutes=1)
        with closing(sqlite3.connect(self.data / "projects.db")) as database, database:
            database.executemany(
                "INSERT INTO messages(id, thread_id, role, content, created_at) VALUES (?, ?, ?, ?, ?)",
                [(mid, tid, role, text, (start + timedelta(seconds=i)).isoformat().replace("+00:00", "Z"))
                 for i, (mid, role, text) in enumerate(history)],
            )

        await self.open(width, height, mobile=mobile, thread=tid)
        await self.visible('#message-list > [data-msg-id="msg_reply_two"] > .msg-bubble')

        self.set_reply("The release checklist is updated.")
        async with self.websocket() as ws:
            await self.fill("#composer-input", "Please update the checklist.")
            await self.click("#btn-send", touch=mobile)
            done = await self.event(ws, "message.done", lambda data: data["thread_id"] == tid)
        await self.wait(f"""q('#message-list > [data-msg-id="{done["message"]["id"]}"] > .msg-bubble')
            ?.textContent.trim() === 'The release checklist is updated.' && !q('#message-list .msg-wrap.is-streaming')""")
        await self.wait("""[...document.querySelectorAll('#message-list > .role-user > .msg-bubble')]
            .some(bubble => bubble.textContent.trim() === 'Please update the checklist.')""")

        timeline = await self.cdp.eval_js(f"""(() => {{
            const list = document.querySelector('#message-list');
            const rows = {json.dumps([mid for mid, _, _ in history])}.map(id =>
                list.querySelector(`[data-msg-id="${{id}}"]`));
            const hasBox = node => Boolean(node?.checkVisibility() &&
                node.getBoundingClientRect().width > 0 && node.getBoundingClientRect().height > 0);
            return {{
                replies: [rows[2], rows[4]].map(row => {{
                    const bubble = row?.querySelector(':scope > .msg-bubble');
                    return {{
                        text: bubble?.textContent.trim() ?? null,
                        visible: hasBox(bubble),
                        direct: row?.parentElement === list,
                        folded: Boolean(row?.closest('.bg-group-fold') || row?.querySelector('.checkin-fold')),
                    }};
                }}),
                reports: [rows[1], rows[3]].map(row => {{
                    const report = row?.querySelector(':scope > .report-fold');
                    return row?.parentElement === list && report?.open === false &&
                        hasBox(report.querySelector('summary'));
                }}),
                groups: [...list.querySelectorAll('.bg-group-fold > summary')].map(summary => summary.textContent.trim()),
                overflow: Math.max(...[document.documentElement, document.querySelector('#app'),
                    document.querySelector('#messages-container')].map(node => node.scrollWidth - node.clientWidth)),
            }};
        }})()""")
        self.assertEqual(timeline["replies"], [
            {"text": text, "visible": True, "direct": True, "folded": False}
            for _, role, text in history if role == "assistant"
        ], timeline)
        self.assertEqual(timeline["reports"], [True, True], timeline)
        self.assertEqual(timeline["groups"], [], timeline)
        self.assertEqual(timeline["overflow"], 0, timeline)
        await self.assert_swipe_layout(width, height)

    async def test_desktop_resize_preserves_unread_in_hidden_worker(self):
        project = self.new_project("Hidden worker")
        pid = project["project"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Worker to hide", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        path = f"/api/threads/{worker}"
        await self.open(thread=worker)
        await self.fill("#worker-composer-input", "Start following the transcript")
        async with self.websocket() as ws:
            await self.click("#worker-btn-send")
            first_done = await self.event(ws, "message.done", lambda data: data["thread_id"] == worker)
            await self.event(ws, "thread.read", lambda data: (
                data["thread_id"] == worker and data["last_read_message_id"] == first_done["message"]["id"]
            ))
        await self.focus("#composer-input")
        await self.cdp.set_viewport(820, 1180, mobile=True)
        await self.wait("!q('#worker-pane').checkVisibility() && q('#coordinator-pane').checkVisibility()")

        self.set_reply("A reply while the Worker is hidden.\n\n" + "More detail.\n\n" * 70)
        async with self.websocket() as ws:
            first = await self.forward_unread_note(ws, project["coordinator"]["id"], worker, "Run while the pane is hidden")
            done = await self.event(ws, "message.done", lambda data: data["thread_id"] == worker)
            row = f'[data-msg-id="{done["message"]["id"]}"]'
            await self.wait(f"q({json.dumps(row)})?.textContent.includes('A reply while the Worker is hidden.')")
            self.assertFalse(await self.cdp.eval_js("!!document.querySelector('#worker-pane .unread-divider')"))
            self.set_reply("A second reply while hidden.")
            await self.forward_unread_note(ws, project["coordinator"]["id"], worker, "Another hidden update")
            await self.event(ws, "message.done", lambda data: data["thread_id"] == worker)
        await self.wait(f"q('#worker-pane .unread-divider')?.dataset.beforeMessage === {json.dumps(first['id'])}")
        await self.cdp.set_viewport(1440, 900)
        await self.wait(f"q('#worker-pane').checkVisibility() && "
                        f"q('#worker-pane .unread-divider')?.dataset.beforeMessage === {json.dumps(first['id'])}")
        self.assertEqual(await self.cdp.eval_js(f"""(() => {{
            const pane = document.querySelector('#worker-messages-container');
            const reply = pane.querySelector({json.dumps(row)}).getBoundingClientRect();
            const divider = pane.querySelector('.unread-divider').getBoundingClientRect();
            const viewport = pane.getBoundingClientRect();
            return [divider.top >= viewport.top && divider.bottom <= viewport.bottom,
                reply.bottom > viewport.bottom];
        }})()"""), [True, True])
        self.assertEqual(self.api(path)["thread"]["unread_count"], 2)
        await self.assert_swipe_layout(1440, 900)

    async def test_desktop_historical_tool_calls_load_on_demand(self):
        await self.check_historical_tool_calls(1440, 900, mobile=False)

    async def test_mobile_historical_tool_calls_load_on_demand_and_retry(self):
        await self.check_historical_tool_calls(390, 844, mobile=True, retry=True)

    async def check_historical_tool_calls(self, width, height, *, mobile, retry=False):
        project = self.new_project("Historical tools")
        tid = project["coordinator"]["id"]
        if not mobile:
            worker = self.api(f"/api/projects/{project['project']['id']}/threads", "POST", {
                "title": "Other thread", "workspace_mode": "shared", "auto_start": False,
            })["thread"]["id"]
        thread_url = f"/api/threads/{tid}"
        message_id = "msg_tool_history"
        tool_url = f"{thread_url}/messages/{message_id}/tool-calls"
        output = "Historical output " * 4096
        tools = [{
            "id": f"tool-{i}", "name": "read_file", "status": "done", "output": output,
            "parameters": {"Path": f"docs/guide-{i}.md"}, "duration_seconds": 6.4,
        } for i in range(16)]
        with closing(sqlite3.connect(self.data / "projects.db")) as database, database:
            database.execute(
                "INSERT INTO messages(id, thread_id, role, content, tool_calls_json, created_at) "
                "VALUES (?, ?, 'assistant', ?, ?, ?)",
                (message_id, tid, "I read the examples.", json.dumps(tools),
                 datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")),
            )
        # Include optional thinking text in the browser's snapshot for compatibility coverage.
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": f"""(() => {{
            const fetchThread = window.fetch.bind(window);
            window.fetch = async (url, ...args) => {{
                const response = await fetchThread(url, ...args);
                if (url !== {json.dumps(thread_url)} || !response.ok) return response;
                const data = await response.json();
                data.messages[0].thinking = "Fixture thinking text.";
                return Response.json(data);
            }};
        }})()"""})
        await self.open(width, height, mobile=mobile, thread=tid)
        summary = ".activity-fold > summary"
        await self.wait(f"q('{summary} .work-trace-label')?.textContent === 'Work trace' && !q('.activity-fold').open")
        self.assertEqual(await self.cdp.eval_js("document.querySelectorAll('.tool-card').length"), 0)
        await self.wait("!q('.activity-thinking')")
        await self.assert_swipe_layout(width, height)
        message, = self.api(thread_url)["messages"]
        self.assertEqual(len(message["tool_calls"]), 0)
        self.assertTrue(message["tool_calls_omitted"])
        self.assertEqual(message["tool_calls_count"], 16)

        def tool_requests():
            return self.cdp.network_requests.count(("Fetch", self.base + tool_url))

        self.assertEqual(tool_requests(), 0)
        # Hold the successful response to exercise expand/collapse while a request is pending.
        # The optional first failure is confined to fetch, leaving HTTP and console monitoring intact.
        await self.cdp.eval_js(f"""(() => {{
            const realFetch = window.fetch.bind(window);
            const release = new Promise(resolve => {{ window.releaseToolResponse = resolve; }});
            let fail = {json.dumps(retry)};
            window.toolAttempts = 0;
            window.toolResponseDone = false;
            window.fetch = async (url, ...args) => {{
                if (url !== {json.dumps(tool_url)}) return realFetch(url, ...args);
                window.toolAttempts++;
                if (fail) {{
                    fail = false;
                    return new Response('{{"detail":"fixture failure"}}', {{status: 503}});
                }}
                const result = await realFetch(url, ...args);
                await release;
                window.toolResponseDone = true;
                return result;
            }};
        }})()""")
        await self.click(summary, touch=mobile)
        if retry:
            await self.wait("q('.activity-tools-retry')?.textContent === 'Retry'")
            self.assertEqual(await self.cdp.eval_js("document.querySelectorAll('.tool-card').length"), 0)
            await self.click(".activity-tools-retry", touch=mobile)
        await self.wait("q('.activity-tools-status')?.textContent === 'Loading tool calls…'")
        await self.wait("q('.activity-thinking')?.textContent === 'Fixture thinking text.'")
        await self.click(summary, touch=mobile)
        await self.wait("!q('.activity-fold').open")
        await self.click(summary, touch=mobile)
        await self.wait("q('.activity-fold').open && q('.activity-tools-status')?.checkVisibility()")
        if not mobile:
            # Opening the worker leaves the Coordinator's in-flight fold and
            # the originating request in place.
            await self.cdp.eval_js("window.originalToolFold = document.querySelector('.activity-fold')")
            await self.click(f'.thread-item[data-thread-id="{worker}"]')
            await self.wait(f"location.hash === '#thread/{worker}' && q('#worker-pane').checkVisibility() && "
                            "window.originalToolFold.isConnected && window.originalToolFold.open")
            await self.wait("q('.activity-tools-status')?.checkVisibility()")
        else:
            await self.click(summary, touch=True)
            await self.wait("!q('.activity-fold').open")
        await self.cdp.eval_js("window.releaseToolResponse()")
        if mobile:
            await self.wait("window.toolResponseDone")
            await asyncio.sleep(0.05)
            self.assertEqual(await self.cdp.eval_js("document.querySelectorAll('.tool-card').length"), 0)
            await self.click(summary, touch=True)
        await self.wait("document.querySelectorAll('.tool-card').length === 16")
        await self.wait("q('.activity-thinking')?.textContent === 'Fixture thinking text.'")
        self.assertEqual(tool_requests(), 1)
        self.assertEqual(await self.cdp.eval_js("window.toolAttempts"), 1 + retry)
        if not mobile:
            self.assertEqual(await self.cdp.eval_js("window.originalToolFold.querySelectorAll('.tool-card').length"), 16)
        await self.assert_tool_rows_keep_natural_height()
        await self.assert_swipe_layout(width, height)

        await self.click(summary, touch=mobile)
        await self.wait("!q('.activity-fold').open")
        await self.click(summary, touch=mobile)
        await self.wait("q('.activity-fold[open] .tool-card:last-child')?.checkVisibility()")
        self.assertEqual(tool_requests(), 1)
        self.assertEqual(await self.cdp.eval_js("window.toolAttempts"), 1 + retry)

        if not mobile:
            # On reload, the local transcript opens first. A response to that
            # fold must survive the delayed server snapshot (in place without teardown,
            # and even across a full re-render such as language switch).
            await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": f"""(() => {{
                const fetchSnapshot = window.fetch.bind(window);
                const release = new Promise(resolve => {{ window.releaseThreadSnapshot = resolve; }});
                window.threadSnapshotDone = false;
                window.fetch = async (url, ...args) => {{
                    if (url === {json.dumps(thread_url)}) {{
                        await release;
                        const resp = await fetchSnapshot(url, ...args);
                        queueMicrotask(() => {{ window.threadSnapshotDone = true; }});
                        return resp;
                    }}
                    return fetchSnapshot(url, ...args);
                }};
            }})()"""})
            before_reload = tool_requests()
            await self.cdp.reload()
            await self.wait("q('.activity-fold') && !q('.activity-fold').open")
            await self.cdp.eval_js("window.cachedToolFold = document.querySelector('.activity-fold')")
            await self.click(summary)
            await self.wait("document.querySelectorAll('.activity-fold[open] .tool-card').length === 16")
            self.assertEqual(tool_requests(), before_reload + 1)
            await self.cdp.eval_js("window.releaseThreadSnapshot()")
            await self.wait("""window.threadSnapshotDone &&
                window.cachedToolFold.isConnected &&
                document.querySelectorAll('.activity-fold[open] .tool-card').length === 16""")
            self.assertEqual(tool_requests(), before_reload + 1)
            # Language switch forces a full re-render: loaded tool calls must still survive from cache.
            await self.toggle_language()
            await self.wait("""!window.cachedToolFold.isConnected &&
                document.querySelectorAll('.activity-fold[open] .tool-card').length === 16""")
            self.assertEqual(tool_requests(), before_reload + 1)

    async def assert_tool_rows_keep_natural_height(self):
        metrics = await self.cdp.eval_js("""(() => {
            const list = document.querySelector('.activity-fold[open] .activity-tools-inner');
            const rows = [...list.querySelectorAll(':scope > .tool-card')];
            const heights = () => rows.map(row => row.getBoundingClientRect().height);
            const capped = heights();
            const overflow = rows.map(row => Math.max(row.scrollHeight - row.clientHeight,
                row.firstElementChild.scrollHeight - row.firstElementChild.clientHeight));
            list.style.maxHeight = 'none';
            const natural = heights();
            list.style.maxHeight = '';
            const scrollable = list.scrollHeight > list.clientHeight;
            list.scrollTop = list.scrollHeight;
            const lastVisible = rows.at(-1).getBoundingClientRect().bottom <=
                list.getBoundingClientRect().bottom + 1;
            const horizontalOverflow = list.scrollWidth - list.clientWidth;
            return { capped, natural, overflow, scrollable, lastVisible, horizontalOverflow };
        })()""")
        self.assertEqual(len(metrics["capped"]), 16)
        for capped, natural, overflow in zip(metrics["capped"], metrics["natural"], metrics["overflow"], strict=True):
            self.assertGreaterEqual(capped, 28)
            self.assertAlmostEqual(capped, natural, delta=1)
            self.assertLessEqual(overflow, 1)
        self.assertTrue(metrics["scrollable"])
        self.assertTrue(metrics["lastVisible"])
        self.assertLessEqual(metrics["horizontalOverflow"], 1)

    async def test_streaming_tool_fold_collapses_when_message_settles(self):
        tid = self.new_project("Tools")["coordinator"]["id"]
        tools = [{
            "step_type": "tool", "step_index": i, "state": "DONE",
            "tool_name": "read_file", "tool_info": {"parameters": {"Path": f"docs/guide-{i}.md"}},
            "duration_seconds": 6.4,
        } for i in range(16)]
        (self.root / "tool-events.json").write_text(json.dumps(tools))
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": """
            window.WebSocket = class extends WebSocket {
                constructor(url) {
                    super(url);
                    window.toolFixtureSocket = this;
                }
            };
        """})
        await self.open(thread=tid)
        (self.root / "hold-tool-completion").touch()
        # The live WebSocket still carries tools. Simulate a peer that sends just
        # the settled text and status to the browser in its final message update.
        await self.cdp.eval_js("""(() => {
            const socket = window.toolFixtureSocket;
            const handleMessage = socket.onmessage;
            socket.onmessage = (event) => {
                const data = JSON.parse(event.data);
                if (data.type !== "message.done") return handleMessage(event);
                data.type = "message.updated";
                data.data.message.tool_calls = [];
                delete data.data.message.tool_calls_count;
                return handleMessage(new MessageEvent("message", {data: JSON.stringify(data)}));
            };
        })()""")
        await self.fill("#composer-input", "Read the examples")
        async with self.websocket() as ws:
            await self.click("#btn-send")
            await self.wait("q('.activity-fold.is-live:not([open])')")
            await self.click(".activity-fold > summary")
            await self.wait("q('.msg-wrap.is-streaming') && q('.activity-fold[open] .work-tool-label')?.textContent === 'Read files'")
            self.assertEqual(await self.cdp.eval_js("document.querySelectorAll('.tool-card').length"), 0)
            await self.click(".work-tool-group > summary")
            await self.wait("document.querySelectorAll('.activity-fold[open] .tool-card').length === 16")
            (self.root / "complete-tools").touch()
            done = await self.event(ws, "message.done", lambda data: data["thread_id"] == tid)
        self.assertEqual(len(done["message"]["tool_calls"]), 16)
        await self.wait("!q('.msg-wrap.is-streaming') && q('.activity-fold:not([open])')")
        await self.click(".activity-fold > summary")
        await self.wait("!q('.msg-wrap.is-streaming') && document.querySelectorAll('.activity-fold[open] .tool-card').length === 16")
        self.assertFalse(any(url.endswith("/tool-calls") for _, url in self.cdp.network_requests))

        for width, height in ((1440, 900), (390, 844)):
            with self.subTest(viewport=(width, height)):
                await self.cdp.set_viewport(width, height, mobile=width == 390)
                await self.assert_tool_rows_keep_natural_height()

    async def test_live_thinking_excerpt_resizes_with_body_and_preserves_timer(self):
        await self.open(1280, 800)
        await self.click("#btn-mode-chat")
        await self.wait("location.hash.startsWith('#chat/chat_') && q('#composer-wrap').checkVisibility()")
        excerpt = "Comparing both routes, including the elevation gain and the distance to the lake"
        (self.root / "hold-trace-completion").touch()
        (self.root / "trace-steps.json").write_text(json.dumps([
            {"step_type": "thinking", "step_index": 1, "text": excerpt},
        ]))
        await self.fill("#composer-input", "Which route should I take?")
        await self.click("#btn-send")
        await self.wait(f"q('.activity-fold.is-live .work-trace-label')?.textContent === {json.dumps(excerpt)}")
        await self.wait("!q('.activity-fold.is-live > summary').classList.contains('is-morphing')")
        try:
            for width, height in ((1280, 800), (390, 844)):
                await self.cdp.set_viewport(width, height, mobile=width == 390)
                await self.wait(f"innerWidth === {width}")
                for size in ("compact", "standard", "large"):
                    await self.cdp.eval_js(f"""(() => {{
                        const select = document.querySelector('#settings-font-size');
                        select.value = '{size}';
                        select.dispatchEvent(new Event('change'));
                    }})()""")
                    await self.wait(f"document.documentElement.dataset.fontSize === '{size}'")
                    geometry = await self.cdp.eval_js("""(() => {
                        const row = document.querySelector('.activity-fold.is-live > summary');
                        const label = row.querySelector('.work-trace-label');
                        const bounds = row.getBoundingClientRect();
                        const tail = [...row.querySelectorAll('.work-trace-sep,.work-trace-elapsed,.work-trace-caret')];
                        return {
                            font: parseFloat(getComputedStyle(label).fontSize),
                            body: parseFloat(getComputedStyle(row).getPropertyValue('--fs-body')),
                            overflow: getComputedStyle(label).textOverflow,
                            widths: [label.clientWidth, label.scrollWidth, bounds.width],
                            truncated: label.scrollWidth > label.clientWidth,
                            fits: label.clientWidth > 0 && bounds.right <= innerWidth && tail.length === 3 &&
                                tail.every(el => {
                                    const rect = el.getBoundingClientRect();
                                    return getComputedStyle(el).fontSize === '13px' && rect.width > 0 &&
                                        rect.right <= bounds.right + 0.5 && rect.top >= bounds.top &&
                                        rect.bottom <= bounds.bottom && rect.left >= label.getBoundingClientRect().right;
                                }),
                        };
                    })()""")
                    self.assertEqual(geometry["font"], geometry["body"] - 0.5)
                    self.assertEqual(geometry["overflow"], "ellipsis")
                    self.assertEqual(geometry["truncated"], width == 390, (width, size, geometry))
                    self.assertTrue(geometry["fits"], (width, size, geometry))
        finally:
            (self.root / "complete-trace").touch()

    async def test_chat_thinking_excerpt_rotates_and_reloads(self):
        await self.open()
        await self.click("#btn-mode-chat")
        await self.wait("location.hash.startsWith('#chat/chat_') && q('#composer-wrap').checkVisibility()")
        chat = await self.cdp.eval_js("location.hash.split('/')[1]")
        (self.root / "hold-trace-completion").touch()
        (self.root / "trace-steps.json").write_text(json.dumps([
            {"step_type": "thinking", "step_index": 1, "text": "**Comparing the two routes**"},
            {"step_type": "thinking", "step_index": 2, "text": "## Checking trail conditions\n\nThe upper trail is dry."},
        ]))
        self.set_reply("Take the upper trail.")
        await self.fill("#composer-input", "Which route should I take?")
        await self.click("#btn-send")
        await self.wait("q('.activity-fold.is-live:not([open]) .work-trace-label')?.textContent === 'Comparing the two routes'")
        await self.click(".activity-fold > summary")
        await self.wait("q('.activity-fold[open] .work-trace-body')?.textContent.includes('upper trail is dry')")
        await self.wait("q('.activity-fold[open] .work-trace-label')?.textContent === 'Checking trail conditions'")
        await self.wait("getComputedStyle(q('.activity-fold .work-trace-label')).maskImage.includes('linear-gradient')")
        await self.wait("!q('.work-trace-previous')")
        (self.root / "complete-trace").touch()
        settled = "q('.activity-fold:not(.is-live):not([open]) .work-trace-label')?.textContent.startsWith('Thought for ')"
        await self.wait(settled)
        await self.cdp.reload()
        await self.wait(settled)
        self.assertGreater(self.api(f"/api/chats/{chat}/messages")["messages"][-1]["worked_ms"], 0)
        await self.click(".activity-fold > summary")
        await self.wait("q('.work-trace-body')?.textContent.includes('upper trail is dry')")

    async def test_live_thinking_resets_between_tools_and_reply(self):
        tid = self.new_project("Thinking phases")["coordinator"]["id"]
        await self.open(thread=tid)
        labels = await self.cdp.eval_js("""(async () => {
            const {state, conversationPanes} = await import('./static/app/state.js');
            const {renderMessages, updateStreamingMessageDom} = await import('./static/app/timeline.js');
            const pane = conversationPanes.coordinator, tid = pane.activeThreadId;
            const m = {id: 'sample', thread_id: tid, role: 'assistant', status: 'streaming',
                created_at: new Date().toISOString(), content: '', tool_calls: [],
                work_trace: [{kind: 'thinking', text: '## Review the inputs'}]};
            state.messagesByThread[tid] = [m];
            renderMessages(pane);
            const label = () => document.querySelector('.activity-fold.is-live .work-trace-label').textContent;
            const labels = [label()];
            const patch = mode => {
                updateStreamingMessageDom(tid, m.id, mode);
                labels.push(label());
            };
            m.work_trace.push({kind: 'tool', tool_id: 't', tool_name: 'read_file'});
            m.tool_calls.push({id: 't', name: 'read_file', status: 'running'});
            patch('tools');
            m.tool_calls[0].status = 'done';
            patch('tools');
            m.work_trace.push({kind: 'thinking', text: '## Compare the results'});
            patch('trace');
            m.content = 'The files match.';
            patch('text');
            return labels;
        })()""")
        self.assertEqual(labels, ["Review the inputs", "Reading files", "Working", "Compare the results", "Working"])

    async def test_work_trace_follows_streaming_reply_and_manual_toggles(self):
        tid = self.new_project("Trace")["coordinator"]["id"]
        await self.open(thread=tid)
        await self.cdp.eval_js("""(async () => {
            const {state, conversationPanes} = await import('./static/app/state.js');
            const {renderMessages, updateStreamingMessageDom} = await import('./static/app/timeline.js');
            const pane = conversationPanes.coordinator, tid = pane.activeThreadId;
            const m = {id: 'sample', thread_id: tid, role: 'assistant', status: 'streaming',
                created_at: new Date().toISOString(), content: '', tool_calls: [{id: 't', name: 'read_file', status: 'done'}],
                work_trace: [{kind: 'thinking', text: 'Plan'}, {kind: 'tool', tool_id: 't', tool_name: 'read_file'}]};
            state.messagesByThread[tid] = [m];
            renderMessages(pane);
            window.patchTrace = (content, mode, status = 'streaming') => {
                Object.assign(m, {content, status});
                if (mode === 'render') renderMessages(pane);
                else updateStreamingMessageDom(tid, m.id, mode);
                return document.querySelector('.activity-fold').open;
            };
        })()""")
        await self.wait("q('.activity-fold.is-live:not([open])')")
        await self.click(".activity-fold > summary")
        await self.wait("q('.activity-fold[open] .work-trace-thinking')")
        self.assertTrue(await self.cdp.eval_js("patchTrace('', 'trace')"))
        self.assertTrue(await self.cdp.eval_js("patchTrace('', 'render')"))
        await self.click(".work-tool-group > summary")
        await self.wait("q('.work-tool-group[open] .tool-card')")
        self.assertFalse(await self.cdp.eval_js("patchTrace('Checking', 'text')"))
        self.assertFalse(await self.cdp.eval_js("patchTrace('', 'text')"))
        self.assertFalse(await self.cdp.eval_js("patchTrace('Answer', 'trace')"))
        self.assertFalse(await self.cdp.eval_js("patchTrace('Answer', 'text')"))
        await self.click(".activity-fold > summary")
        await self.wait("q('.activity-fold[open] .work-tool-group[open]')")
        self.assertTrue(await self.cdp.eval_js("patchTrace('Answer continued', 'text')"))
        self.assertTrue(await self.cdp.eval_js("patchTrace('Answer continued', 'render')"))
        self.assertTrue(await self.cdp.eval_js("patchTrace('Answer complete', 'full', 'done')"))
        await self.click(".activity-fold > summary")
        await self.wait("q('.activity-fold:not([open])')")
        self.assertFalse(await self.cdp.eval_js("patchTrace('Answer complete', 'full', 'done')"))
        # Replace the row before the browser delivers the queued toggle.
        self.assertTrue(await self.cdp.eval_js("""(() => {
            document.querySelector('.activity-fold > summary').click();
            return patchTrace('Answer complete', 'full', 'done');
        })()"""))
        self.assertFalse(await self.cdp.eval_js("""(() => {
            document.querySelector('.activity-fold > summary').click();
            return patchTrace('Answer complete', 'full', 'done');
        })()"""))

    async def test_mobile_long_message_text_wraps_inside_both_bubbles(self):
        tid = self.new_project("Message wrapping")["coordinator"]["id"]
        token = "LongUnbrokenTokenSegment1234567890ABCDEFGHIJKLMN"
        url = f"https://example.invalid/base/{token}?table=tblExample123&view=vewExample456"
        path = f"/fixture/{token * 2}.txt"
        message = f"{url}\n\n[{url}]({url})\n\n{path}\n\n[{path}]({path})\n\n{token * 2}"
        self.set_reply(message)
        async with self.websocket() as ws:
            self.api(f"/api/threads/{tid}/messages", "POST", {"content": message})
            await self.event(ws, "message.done", lambda d: d["thread_id"] == tid)
        await self.open(390, 844, mobile=True, thread=tid)
        for role in ("user", "assistant"):
            with self.subTest(role=role):
                selector = json.dumps(f".msg-wrap.role-{role} .msg-bubble")
                await self.wait(f"q({selector})?.textContent.includes({json.dumps(token * 2)})")
                metrics = await self.cdp.eval_js(f"""(() => {{
                    const bubble = document.querySelector({selector});
                    const bounds = bubble.getBoundingClientRect();
                    const pane = bubble.closest('.messages-container');
                    const paneLeft = pane.getBoundingClientRect().left + pane.clientLeft;
                    const walker = document.createTreeWalker(bubble, NodeFilter.SHOW_TEXT);
                    const range = document.createRange();
                    let right = 0;
                    let urlRight = 0;
                    let fragments = 0;
                    for (let node; (node = walker.nextNode());) {{
                        range.selectNodeContents(node);
                        for (const rect of range.getClientRects()) {{
                            right = Math.max(right, rect.right);
                            if (bubble.firstElementChild.contains(node)) {{
                                urlRight = Math.max(urlRight, rect.right);
                            }}
                            fragments++;
                        }}
                    }}
                    return {{urlRight, right, fragments, bubbleLeft: bounds.left, bubbleRight: bounds.right,
                        paneLeft, paneRight: paneLeft + pane.clientWidth,
                        scrollWidth: bubble.scrollWidth, clientWidth: bubble.clientWidth,
                        links: Array.from(bubble.querySelectorAll('a[href]'), a => a.getAttribute('href')),
                        files: Array.from(bubble.querySelectorAll('.local-file-ref'), el => el.dataset.previewPath)}};
                }})()""")
                self.assertGreater(metrics["fragments"], 0, metrics)
                self.assertEqual(metrics["links"], [url, url], metrics)
                self.assertEqual(metrics["files"], [path], metrics)
                self.assertGreater(metrics["urlRight"], metrics["bubbleLeft"], metrics)
                self.assertLessEqual(metrics["urlRight"], metrics["bubbleRight"] + 1, metrics)
                self.assertLessEqual(metrics["right"], metrics["bubbleRight"] + 1, metrics)
                self.assertLessEqual(metrics["scrollWidth"], metrics["clientWidth"] + 1, metrics)
                self.assertGreaterEqual(metrics["bubbleLeft"], metrics["paneLeft"] - 1, metrics)
                self.assertLessEqual(metrics["bubbleRight"], metrics["paneRight"] + 1, metrics)
        await self.assert_swipe_layout(390, 844)

    async def test_mobile_long_local_file_ref_flows_inline_and_wraps_flush_left(self):
        project = self.new_project("long-file-ref")
        tid = project["coordinator"]["id"]
        workspace = Path(project["project"]["workspace_path"])
        long_name = "projects.db.pre-782cfb6-restart-20261124T152540+0800.bak"
        long_file = workspace / long_name
        long_file.write_text("backup snapshot", encoding="utf-8")
        short_files = {
            "terrace": "binary note",
            "projects.db": "live db",
            "web.sock": "socket note",
        }
        for name, body in short_files.items():
            (workspace / name).write_text(body, encoding="utf-8")
        message = (
            f"- 进程：指向 [terrace](file://{workspace / 'terrace'}) 与 "
            f"[web.sock](file://{workspace / 'web.sock'})。\n"
            f"- 备份与数据库：热备 [{long_name}](file://{long_file}) 与线上 "
            f"[projects.db](file://{workspace / 'projects.db'}) 均通过校验。"
        )
        self.set_reply(message)
        async with self.websocket() as ws:
            self.api(f"/api/threads/{tid}/messages", "POST", {"content": "Show backup status"})
            await self.event(ws, "message.done", lambda d: d["thread_id"] == tid)
        await self.open(390, 844, mobile=True, thread=tid)
        await self.wait(f"document.querySelectorAll('.role-assistant .local-file-ref').length === 4")

        metrics = await self.cdp.eval_js(f"""(() => {{
            const bubble = document.querySelector('.role-assistant .md-body');
            const bubbleRect = bubble.getBoundingClientRect();
            const refs = [...bubble.querySelectorAll('.local-file-ref')];
            const longRef = refs.find(el => el.textContent.trim() === {json.dumps(long_name)});
            const shortRefs = refs.filter(el => el !== longRef);
            const li = longRef.closest('li');
            const liRect = li.getBoundingClientRect();
            const prefixNode = longRef.previousSibling;
            const range = document.createRange();
            range.selectNodeContents(prefixNode);
            const prefixRects = [...range.getClientRects()];
            const prefixLast = prefixRects[prefixRects.length - 1];
            const longRects = [...longRef.getClientRects()].filter(r => r.width > 0 && r.height > 0);
            const style = getComputedStyle(longRef);
            const shortStats = shortRefs.map(el => {{
                const rects = [...el.getClientRects()].filter(r => r.width > 0 && r.height > 0);
                return {{
                    text: el.textContent.trim(),
                    tag: el.tagName,
                    role: el.getAttribute('role'),
                    tabIndex: el.tabIndex,
                    display: getComputedStyle(el).display,
                    rectCount: rects.length,
                    lines: new Set(rects.map(r => Math.round(r.top))).size,
                    maxRight: Math.max(...rects.map(r => r.right)),
                }};
            }});
            return {{
                tag: longRef.tagName,
                role: longRef.getAttribute('role'),
                tabIndex: longRef.tabIndex,
                display: style.display,
                textAlign: style.textAlign,
                boxDecorationBreak: style.boxDecorationBreak || style.webkitBoxDecorationBreak || '',
                bubbleLeft: bubbleRect.left,
                bubbleRight: bubbleRect.right,
                scrollWidth: bubble.scrollWidth,
                clientWidth: bubble.clientWidth,
                liLeft: liRect.left,
                liRight: liRect.right,
                prefixLast: {{
                    left: prefixLast.left, right: prefixLast.right,
                    top: prefixLast.top, bottom: prefixLast.bottom,
                }},
                longRects: longRects.map(r => ({{
                    left: r.left, right: r.right, top: r.top, bottom: r.bottom,
                    width: r.width, height: r.height,
                }})),
                shortStats,
            }};
        }})()""")

        self.assertEqual((metrics["tag"], metrics["role"], metrics["tabIndex"]), ("SPAN", "button", 0), metrics)
        self.assertEqual(metrics["display"], "inline", metrics)
        self.assertIn(metrics["textAlign"], ("start", "left"), metrics)
        self.assertLessEqual(metrics["scrollWidth"], metrics["clientWidth"] + 1, metrics)

        # Short filenames remain crisp single-line inline pills.
        self.assertEqual(len(metrics["shortStats"]), 3, metrics)
        for item in metrics["shortStats"]:
            self.assertEqual((item["tag"], item["role"], item["tabIndex"]), ("SPAN", "button", 0), item)
            self.assertEqual(item["display"], "inline", item)
            self.assertEqual(item["lines"], 1, item)
            self.assertLessEqual(item["maxRight"], metrics["bubbleRight"] + 1, item)

        # Long filename flows inline on the same line after "热备 " and wraps flush-left.
        rects = metrics["longRects"]
        self.assertGreaterEqual(len(rects), 2, metrics)
        first, second = rects[0], rects[1]
        prefix = metrics["prefixLast"]
        first_mid = (first["top"] + first["bottom"]) / 2
        self.assertGreaterEqual(first_mid, prefix["top"] - 2, metrics)
        self.assertLessEqual(first_mid, prefix["bottom"] + 2, metrics)
        self.assertGreaterEqual(first["left"], prefix["right"] - 2, metrics)
        self.assertGreater(second["top"], first["top"] + 4, metrics)
        self.assertLessEqual(abs(second["left"] - metrics["liLeft"]), 4, metrics)
        for rect in rects:
            self.assertLessEqual(rect["right"], metrics["bubbleRight"] + 1, metrics)
        await self.assert_swipe_layout(390, 844)

        # Clicking, pressing Enter, and pressing Space on the wrapped inline file ref all open preview.
        long_selector = f'.role-assistant .local-file-ref[data-preview-path={json.dumps("file://" + str(long_file))}]'
        point = await self.cdp.eval_js(f"""(() => {{
            const el = document.querySelector({json.dumps(long_selector)});
            el.scrollIntoView({{block: 'center', inline: 'nearest'}});
            const rect = [...el.getClientRects()].find(r => r.width > 4 && r.height > 4);
            return [Math.round(rect.left + rect.width / 2), Math.round(rect.top + rect.height / 2)];
        }})()""")
        for event_type in ("mouseMoved", "mousePressed", "mouseReleased"):
            await self.cdp.send("Input.dispatchMouseEvent", {
                "type": event_type, "x": point[0], "y": point[1], "button": "left", "clickCount": 1,
            })
        await self.wait(
            f"!q('#modal-file-preview.hidden') && q('#fp-title').textContent.includes({json.dumps(long_name)})"
            " && q('#fp-body').textContent.includes('backup snapshot')"
        )
        await self.click("#modal-file-preview .modal-close")
        await self.wait("Boolean(q('#modal-file-preview.hidden'))")

        for key, code, key_code in (("Enter", "Enter", 13), (" ", "Space", 32)):
            with self.subTest(key=code):
                await self.focus(long_selector)
                for kind in ("rawKeyDown", "keyUp"):
                    await self.cdp.send("Input.dispatchKeyEvent", {
                        "type": kind, "key": key, "code": code, "modifiers": 0,
                        "windowsVirtualKeyCode": key_code,
                    })
                await self.wait(
                    f"!q('#modal-file-preview.hidden') && q('#fp-title').textContent.includes({json.dumps(long_name)})"
                    " && q('#fp-body').textContent.includes('backup snapshot')"
                )
                await self.click("#modal-file-preview .modal-close")
                await self.wait("Boolean(q('#modal-file-preview.hidden'))")

        # Verify desktop viewport as well.
        await self.cdp.set_viewport(1440, 900, mobile=False)
        desktop = await self.cdp.eval_js(f"""(() => {{
            const bubble = document.querySelector('.role-assistant .md-body');
            const bubbleRect = bubble.getBoundingClientRect();
            const refs = [...bubble.querySelectorAll('.local-file-ref')];
            const longRef = refs.find(el => el.textContent.trim() === {json.dumps(long_name)});
            const prefixRange = document.createRange();
            prefixRange.selectNodeContents(longRef.previousSibling);
            const prefixRects = [...prefixRange.getClientRects()];
            const prefixLast = prefixRects[prefixRects.length - 1];
            const longRects = [...longRef.getClientRects()].filter(r => r.width > 0 && r.height > 0);
            return {{
                scrollWidth: bubble.scrollWidth,
                clientWidth: bubble.clientWidth,
                bubbleRight: bubbleRect.right,
                prefixLast: {{top: prefixLast.top, bottom: prefixLast.bottom, right: prefixLast.right}},
                firstRect: {{top: longRects[0].top, bottom: longRects[0].bottom, left: longRects[0].left}},
                maxRight: Math.max(...longRects.map(r => r.right)),
            }};
        }})()""")
        first_mid = (desktop["firstRect"]["top"] + desktop["firstRect"]["bottom"]) / 2
        self.assertGreaterEqual(first_mid, desktop["prefixLast"]["top"] - 2, desktop)
        self.assertLessEqual(first_mid, desktop["prefixLast"]["bottom"] + 2, desktop)
        self.assertGreaterEqual(desktop["firstRect"]["left"], desktop["prefixLast"]["right"] - 2, desktop)
        self.assertLessEqual(desktop["maxRight"], desktop["bubbleRight"] + 1, desktop)
        self.assertLessEqual(desktop["scrollWidth"], desktop["clientWidth"] + 1, desktop)
        await self.assert_swipe_layout(1440, 900)

        # Composer markdown preview also renders clickable inline .local-file-ref chips.
        await self.fill("#composer-input", f"Check [{long_name}](file://{long_file})")
        await self.click("#btn-composer-md")
        await self.click("#btn-composer-preview")
        await self.click("#composer-preview .local-file-ref")
        await self.wait(
            f"!q('#modal-file-preview.hidden') && q('#fp-title').textContent.includes({json.dumps(long_name)})"
            " && q('#fp-body').textContent.includes('backup snapshot')"
        )
        await self.click("#modal-file-preview .modal-close")
        await self.wait("Boolean(q('#modal-file-preview.hidden'))")

    async def test_thread_link_pills_keep_labels_on_one_line(self):
        project = self.new_project("Thread links")
        tid, pid = project["coordinator"]["id"], project["project"]["id"]
        short_title = "Investigate media upload thread"
        cjk_title = "Review the sample request and check delivery details"
        long_title = "WIDE WORKER WORKFLOW " * 5 + "STATUS OVERVIEW"
        links = []
        for title, caption in (("Video review", short_title), (cjk_title, cjk_title), (long_title, long_title)):
            thread = self.api(f"/api/projects/{pid}/threads", "POST", {
                "title": title, "workspace_mode": "shared", "auto_start": False,
            })["thread"]["id"]
            links.append(f"[{caption}](thread://{thread})")
            if title == long_title:
                self.api(f"/api/threads/{thread}", "PATCH", {"status": "running"})
        self.set_reply(
            f"See {links[0]} for details.\n\n"
            f"这份示例看完可以直接回复（或进入 {links[1]} 写下反馈），我会整理意见并更新演示记录。\n\n"
            f"See {links[2]} for context.\n\n"
            "Open [Review notes](/fixture/notes.txt) or ![Release notes](/fixture/release.txt)."
        )
        async with self.websocket() as ws:
            self.api(f"/api/threads/{tid}/messages", "POST", {"content": "Show thread links"})
            await self.event(ws, "message.done", lambda d: d["thread_id"] == tid)
        await self.open(thread=tid)
        await self.wait("document.querySelectorAll('.role-assistant .thread-ref-link').length === 3")
        for width, height in ((1440, 900), (390, 844)):
            await self.cdp.set_viewport(width, height, mobile=width == 390)
            metrics = await self.cdp.eval_js("""(() => {
                const bubble = document.querySelector('.role-assistant .md-body');
                const [short, cjkLink, long] = bubble.querySelectorAll('.thread-ref-link');
                function textCharRect(textNode, fromEnd) {
                    const text = textNode.textContent || '';
                    const trimmed = fromEnd ? text.trimEnd() : text.trimStart();
                    const idx = fromEnd ? trimmed.length - 1 : text.length - trimmed.length;
                    const r = document.createRange();
                    r.setStart(textNode, Math.max(0, idx));
                    r.setEnd(textNode, Math.min(text.length, idx + 1));
                    return r.getBoundingClientRect();
                }
                function measureInline(link) {
                    const label = link.querySelector('.thread-ref-label');
                    const r = document.createRange();
                    r.selectNodeContents(label.firstChild);
                    const labelRects = [...r.getClientRects()].filter(rect => rect.width > 0 && rect.height > 0);
                    const linkRects = [...link.getClientRects()].filter(rect => rect.width > 0 && rect.height > 0);
                    const parent = link.parentElement.getBoundingClientRect();
                    const linkStyle = getComputedStyle(link);
                    const labelStyle = getComputedStyle(label);
                    const prevRect = link.previousSibling?.nodeType === Node.TEXT_NODE
                        ? textCharRect(link.previousSibling, true) : null;
                    const nextRect = link.nextSibling?.nodeType === Node.TEXT_NODE
                        ? textCharRect(link.nextSibling, false) : null;
                    const firstLabel = labelRects[0];
                    const lastLabel = labelRects[labelRects.length - 1];
                    const maxOverflow = Math.max(...linkRects.map(rect => Math.max(parent.left - rect.left, rect.right - parent.right)));
                    return {
                        display: linkStyle.display,
                        verticalAlign: linkStyle.verticalAlign,
                        whiteSpace: linkStyle.whiteSpace,
                        labelDisplay: labelStyle.display,
                        labelOverflowX: labelStyle.overflowX,
                        labelEllipsis: labelStyle.textOverflow,
                        clientRectsCount: linkRects.length,
                        lines: new Set(labelRects.map(rect => Math.round(rect.top))).size,
                        overflow: maxOverflow,
                        title: link.title,
                        firstTopDeltaPrev: prevRect && firstLabel ? Math.abs(firstLabel.top - prevRect.top) : null,
                        lastTopDeltaNext: nextRect && lastLabel ? Math.abs(lastLabel.top - nextRect.top) : null,
                        prevToFirstLineDelta: prevRect && firstLabel ? Math.abs(firstLabel.bottom - prevRect.bottom) : null,
                    };
                }
                const layouts = {
                    short: measureInline(short),
                    cjk: measureInline(cjkLink),
                    long: measureInline(long),
                };
                // Constrain the CJK paragraph to 420px so ~110px remains after "进" on line 1,
                // guaranteeing the link starts on the same line and wraps naturally mid-label.
                cjkLink.parentElement.style.width = '420px';
                layouts.cjkWrapped = measureInline(cjkLink);
                cjkLink.parentElement.style.removeProperty('width');
                const files = [...bubble.querySelectorAll('.local-file-ref')].map(file => {
                    const r = document.createRange();
                    r.selectNodeContents(file.firstChild);
                    const rects = [...r.getClientRects()];
                    const bounds = file.getBoundingClientRect();
                    const parent = file.parentElement.getBoundingClientRect();
                    return {
                        lines: new Set(rects.map(rect => Math.round(rect.top))).size,
                        overflow: Math.max(parent.left - bounds.left, bounds.right - parent.right),
                    };
                });
                const dotRect = long.querySelector('.status-dot').getBoundingClientRect();
                const arrowRect = long.querySelector('.thread-ref-arrow').getBoundingClientRect();
                return {
                    layouts,
                    files,
                    dotSize: [dotRect.width, dotRect.height],
                    hasOrb: Boolean(long.querySelector('.status-dot.running .work-orb-svg')?.checkVisibility()),
                    arrowSize: [arrowRect.width, arrowRect.height],
                    bubbleOverflow: bubble.scrollWidth - bubble.clientWidth,
                };
            })()""")
            for name, layout in metrics["layouts"].items():
                with self.subTest(viewport=(width, height), layout=name):
                    self.assertEqual(layout["display"], "inline", layout)
                    self.assertEqual(layout["verticalAlign"], "baseline", layout)
                    self.assertEqual(layout["whiteSpace"], "normal", layout)
                    self.assertEqual((layout["labelDisplay"], layout["labelOverflowX"], layout["labelEllipsis"]),
                                     ("inline", "visible", "clip"), layout)
                    self.assertLessEqual(layout["overflow"], 1.0, layout)
                    # Baseline / vertical alignment matches adjacent inline text (zero sinking!).
                    self.assertLessEqual(layout["firstTopDeltaPrev"], 3.0, layout)
                    if name != "cjk" or width == 390:
                        self.assertLessEqual(layout["lastTopDeltaNext"], 3.0, layout)
            with self.subTest(viewport=(width, height), layout="natural inline wrapping"):
                # CJK paragraph link starts on the SAME line right after preceding prose and wraps naturally!
                cjk_wrap = metrics["layouts"]["cjkWrapped"]
                self.assertGreaterEqual(cjk_wrap["clientRectsCount"], 2, cjk_wrap)
                self.assertGreaterEqual(cjk_wrap["lines"], 2, cjk_wrap)
                self.assertLessEqual(cjk_wrap["firstTopDeltaPrev"], 3.0, cjk_wrap)
                self.assertLessEqual(cjk_wrap["lastTopDeltaNext"], 3.0, cjk_wrap)
                # Long thread link wraps across multiple lines instead of truncating or overflowing.
                long_layout = metrics["layouts"]["long"]
                self.assertGreaterEqual(long_layout["clientRectsCount"], 2, long_layout)
                self.assertGreaterEqual(long_layout["lines"], 2, long_layout)
                self.assertIn(long_title, long_layout["title"])
                self.assertIn("Video review", metrics["layouts"]["short"]["title"])
                if width == 390:
                    # On 390px mobile, CJK prose + link wraps naturally even without forced width.
                    self.assertGreaterEqual(metrics["layouts"]["cjk"]["clientRectsCount"], 2, metrics["layouts"]["cjk"])
                    self.assertLessEqual(metrics["layouts"]["cjk"]["firstTopDeltaPrev"], 3.0, metrics["layouts"]["cjk"])
                    self.assertLessEqual(metrics["layouts"]["cjk"]["lastTopDeltaNext"], 3.0, metrics["layouts"]["cjk"])
            with self.subTest(viewport=(width, height), layout="file links and thread icons"):
                self.assertEqual([file["lines"] for file in metrics["files"]], [1, 1])
                self.assertTrue(all(file["overflow"] <= 1.0 for file in metrics["files"]))
                self.assertEqual(metrics["dotSize"], [6, 6], metrics)
                self.assertTrue(metrics["hasOrb"], metrics)
                self.assertTrue(all(dim > 0 for dim in metrics["arrowSize"]), metrics)
                self.assertLessEqual(metrics["bubbleOverflow"], 1, metrics)
                await self.assert_swipe_layout(width, height)

    async def test_markdown_thematic_breaks_in_assistant_reply(self):
        tid = self.new_project("Thematic breaks")["coordinator"]["id"]
        self.set_reply("Intro\n\n---\n\n***\n\n___\n\n- First\n* * *\n- Second\n\n"
                       "```text\n---\n```\n\n| Item | State |\n| --- | --- |\n| One | Ready |\n\n---")
        async with self.websocket() as ws:
            self.api(f"/api/threads/{tid}/messages", "POST", {"content": "Show thematic breaks"})
            await self.event(ws, "message.done", lambda d: d["thread_id"] == tid)
        await self.cdp.send("Emulation.setEmulatedMedia", {
            "features": [{"name": "prefers-color-scheme", "value": "light"}],
        })
        await self.open(390, 844, mobile=True, thread=tid)
        await self.wait("q('.role-assistant .md-body table td')?.textContent === 'One'")
        colors = []
        for theme in ("light", "dark"):
            with self.subTest(theme=theme):
                metrics = await self.cdp.eval_js("""(() => {
                    const bubble = document.querySelector('.role-assistant .md-body');
                    const rules = [...bubble.querySelectorAll(':scope > hr')];
                    return {
                        rules: rules.map(rule => {
                            const {borderTopStyle, borderTopWidth, borderTopColor, marginTop, marginBottom}
                                = getComputedStyle(rule);
                            return [borderTopStyle, borderTopWidth, borderTopColor, marginTop, marginBottom];
                        }),
                        theme: document.documentElement.dataset.theme,
                        paragraphs: [...bubble.querySelectorAll(':scope > p, :scope > .md-block > p')].map(p => p.textContent),
                        last: bubble.lastElementChild.tagName,
                        code: bubble.querySelector('pre code').textContent,
                        cells: [...bubble.querySelectorAll('table th, table td')].map(cell => cell.textContent),
                    };
                })()""")
                self.assertEqual(metrics["theme"], theme, metrics)
                self.assertEqual(metrics["paragraphs"], ["Intro"], metrics)
                self.assertEqual(metrics["last"], "HR", metrics)
                self.assertEqual(metrics["code"], "---\n", metrics)
                self.assertEqual(metrics["cells"], ["Item", "State", "One", "Ready"], metrics)
                self.assertEqual(len(metrics["rules"]), 5, metrics)
                for style, width, color, top, bottom in metrics["rules"]:
                    self.assertEqual((style, width, top, bottom), ("solid", "1px", "14px", "14px"))
                colors.append(metrics["rules"][0][2])
                await self.assert_swipe_layout(390, 844)
            if theme == "light":
                await self.open_phone_sidebar()
                await self.choose_theme("dark", touch=True)
                await self.click("#btn-close-sidebar", touch=True)
        self.assertEqual(len(set(colors)), 2, colors)

    async def test_mobile_automatic_unread_divider_counts_visible_conversation_messages(self):
        for count in (1, 2, 3):
            with self.subTest(visible_messages=count):
                tid = self.new_project(f"Unread threshold {count}")["coordinator"]["id"]
                path = f"/api/threads/{tid}"
                prefix = f"msg_threshold_{count}_"
                previous = prefix + "read"
                first = prefix + "first"
                self.seed_unread_transcript(tid, [
                    (previous, "assistant", "Read before leaving.", []),
                    (first, "assistant", "First unread paragraph.\n\n" * 55, []),
                    (prefix + "report1", "worker_report", "First background report.", []),
                    (prefix + "tool", "assistant", "", [{"name": "inspect", "status": "done"}]),
                    (prefix + "report2", "worker_report", "Second background report.", []),
                ] + [(prefix + str(i), "assistant", f"Visible update {i}.", []) for i in range(2, count + 1)])
                thread = self.api(path + "/read", "POST", {"message_id": previous})["thread"]
                self.assertEqual(thread["unread_count"], count + 3)
                await self.open(390, 844, mobile=True, thread=tid)
                last = prefix + (str(count) if count > 1 else "report2")
                if count == 1:
                    # The final raw report belongs to the collapsed group and has no visible row.
                    await self.wait(f"location.hash === '#thread/{tid}' && q('[data-msg-id={first}]') && q('.bg-group-fold')")
                else:
                    await self.wait(f"location.hash === '#thread/{tid}' && q('[data-msg-id={last}]') && q('.bg-group-fold')")
                divider = "document.querySelector('#messages-container .unread-divider')"
                if count == 3:
                    await self.wait(f"{divider}?.dataset.beforeMessage === {json.dumps(first)}")
                else:
                    self.assertFalse(await self.cdp.eval_js(f"!!{divider}"))
                    await self.wait("""(() => {
                        const box = q('#messages-container');
                        return box.scrollHeight - box.clientHeight - box.scrollTop <= 1;
                    })()""")
                    await self.wait(f"!q('[data-thread-id={tid}] .unread-badge')")
                    bookmark = first
                    async with self.websocket() as ws:
                        await self.mark_unread_from(f"[data-msg-id={bookmark}]")
                        await self.event(ws, "thread.read", lambda d: d["thread_id"] == tid and d["unread_count"] > 0)
                    await self.wait(f"{divider}?.dataset.beforeMessage === {json.dumps(bookmark)}")
                    stale = self.api(path + "/read", "POST", {"message_id": previous})["thread"]
                    self.assertTrue(stale["read_watermark_manual"])
                    await self.cdp.reload()
                    await self.wait(f"{divider}?.dataset.beforeMessage === {json.dumps(bookmark)}")

    async def test_unread_divider_pill_stays_on_one_line(self):
        project = self.new_project("Reading")
        coord = project["coordinator"]["id"]
        worker = self.api(f"/api/projects/{project['project']['id']}/threads", "POST", {
            "title": "Reading worker", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        path = f"/api/threads/{worker}"
        self.set_reply("\n\n".join(f"Unread paragraph {i}." for i in range(45)))
        async with self.websocket() as ws:
            for prompt in ("First unread update", "Second unread update"):
                self.api(f"{path}/messages", "POST", {"content": prompt})
                await self.event(ws, "message.done", lambda d: d["thread_id"] == worker)
        marked = self.api(f"{path}/read", "POST", {"message_id": "", "force": True})
        self.assertEqual(marked["thread"]["unread_count"], 2)
        await self.cdp.send("Emulation.setEmulatedMedia", {
            "features": [{"name": "prefers-color-scheme", "value": "light"}],
        })
        await self.open(390, 844, mobile=True, thread=coord)
        await self.open_phone_sidebar()
        await self.click(f"#worker-list [data-thread-id='{worker}']", touch=True)

        async def assert_divider(label, theme):
            await self.wait(f"""q('.unread-divider-pill > span')?.textContent === {json.dumps(label)} &&
                q('.unread-divider-pill').checkVisibility() && !q('#sidebar.open') &&
                document.documentElement.dataset.theme === {json.dumps(theme)}""")
            metrics = await self.cdp.eval_js("""(() => {
                const divider = document.querySelector('.unread-divider');
                const pill = divider.querySelector('.unread-divider-pill');
                const label = pill.querySelector('span');
                const button = pill.querySelector('button');
                const svg = button.querySelector('svg');
                const range = document.createRange();
                range.selectNodeContents(label.firstChild);
                const measure = () => {
                    const pillRect = pill.getBoundingClientRect();
                    const dividerRect = divider.getBoundingClientRect();
                    const labelRect = range.getBoundingClientRect();
                    const buttonRect = button.getBoundingClientRect();
                    const svgRect = svg?.getBoundingClientRect();
                    const centerX = rect => rect.left + rect.width / 2;
                    const centerY = rect => rect.top + rect.height / 2;
                    const width = button.computedStyleMap().get('width');
                    return {
                        cssWidth: width.unit === 'px' ? width.value : null,
                        buttonWidth: buttonRect.width,
                        buttonHeight: buttonRect.height,
                        leftInset: buttonRect.left - pillRect.left,
                        rightInset: pillRect.right - buttonRect.right,
                        svgHidden: svg?.getAttribute('aria-hidden') === 'true',
                        svgOffsetX: svgRect ? centerX(svgRect) - centerX(buttonRect) : null,
                        svgOffsetY: svgRect ? centerY(svgRect) - centerY(buttonRect) : null,
                        svgLabelOffset: svgRect ? centerY(svgRect) - centerY(label.getBoundingClientRect()) : null,
                        lines: range.getClientRects().length, height: pillRect.height,
                        pillOffset: pillRect.x + pillRect.width / 2 - (dividerRect.x + dividerRect.width / 2),
                        buttonOffset: buttonRect.y + buttonRect.height / 2 - (pillRect.y + pillRect.height / 2),
                        overflow: Math.max(pill.scrollWidth - pill.clientWidth,
                            pillRect.left - Math.min(labelRect.left, buttonRect.left),
                            Math.max(labelRect.right, buttonRect.right) - pillRect.right),
                    };
                };
                const normal = measure();
                // Exercise the intrinsic-width case even when Chrome gives the transcript ample room.
                divider.style.width = 'min-content';
                const intrinsic = measure();
                divider.style.removeProperty('width');
                const {whiteSpace, flexShrink, overflowWrap} = getComputedStyle(pill);
                return {normal, intrinsic, whiteSpace, flexShrink, overflowWrap};
            })()""")
            for sizing in ("normal", "intrinsic"):
                layout = metrics[sizing]
                self.assertEqual(layout["lines"], 1, (sizing, metrics))
                self.assertLessEqual(layout["height"], 32, (sizing, layout))
                self.assertAlmostEqual(layout["pillOffset"], 0, delta=1, msg=sizing)
                self.assertAlmostEqual(layout["buttonOffset"], 0, delta=1, msg=sizing)
                self.assertLessEqual(layout["overflow"], 0, (sizing, layout))
                self.assertEqual(layout["cssWidth"], 22, (sizing, layout))
                self.assertEqual((layout["buttonWidth"], layout["buttonHeight"]), (22, 22), (sizing, layout))
                self.assertGreaterEqual(min(layout["leftInset"], layout["rightInset"]), 2, (sizing, layout))
                self.assertTrue(layout["svgHidden"], (sizing, layout))
                self.assertAlmostEqual(layout["svgOffsetX"], 0, delta=1, msg=sizing)
                self.assertAlmostEqual(layout["svgOffsetY"], 0, delta=1, msg=sizing)
                self.assertAlmostEqual(layout["svgLabelOffset"], 0, delta=2, msg=sizing)
            self.assertEqual(metrics["whiteSpace"], "nowrap")
            self.assertEqual(metrics["flexShrink"], "0")
            self.assertNotEqual(metrics["overflowWrap"], "anywhere")

        for width, height in ((390, 844), (320, 568), (1440, 900)):
            mobile = width <= 760
            await self.cdp.set_viewport(width, height, mobile=mobile)
            await self.wait(f"Math.round(q('#app').getBoundingClientRect().height) === {height}")
            if not mobile:
                await self.wait("!q('#sidebar.open') && Math.abs(q('#sidebar').getBoundingClientRect().left) <= 1 && q('#btn-terrace-settings')?.checkVisibility()")
            for label, theme, action in (
                ("New", "light", "lang"), ("新", "light", "dark"),
                ("新", "dark", "lang"), ("New", "dark", "light"),
            ):
                with self.subTest(viewport=(width, height), label=label, theme=theme):
                    await assert_divider(label, theme)
                    await self.assert_swipe_layout(width, height)
                if mobile:
                    await self.open_phone_sidebar()
                if action == "lang":
                    prev_lang = await self.cdp.eval_js("window.TerraceI18n?.getLang()")
                    await self.toggle_language(touch=mobile)
                    await self.wait(f"window.TerraceI18n?.getLang() !== {json.dumps(prev_lang)}")
                else:
                    await self.choose_theme(action, touch=mobile)
                if mobile:
                    await self.click("#btn-close-sidebar", touch=True)
                    await self.wait("!q('#sidebar.open')")

        async with self.websocket() as ws:
            await self.click(".unread-divider-pill button > svg")
            await self.event(ws, "thread.read", lambda d: d["thread_id"] == worker and d["unread_count"] == 0)
        await self.wait("!q('.unread-divider')")

    async def test_desktop_markdown_stream_and_persisted_read_divider(self):
        project = self.new_project("Reading")
        pid, coord = project["project"]["id"], project["coordinator"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Reading worker", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        thread_path = f"/api/threads/{worker}"
        row = f"[data-thread-id='{worker}']"
        await self.open(thread=worker)
        await self.focus("#worker-composer-input")
        await self.type_text("- first")
        await self.press("Enter", 13)
        await self.type_text("second")
        await self.press("Enter", 13, modifiers=8)
        await self.press("Tab", 9)
        await self.type_text("nested")
        prompt = "- first\n- second\n  - nested"
        await self.wait(f"val('#worker-composer-input') === {json.dumps(prompt)}")
        await self.click("#worker-btn-composer-md")
        await self.visible("#worker-composer-md-toolbar")
        await self.click("#worker-btn-composer-preview")
        await self.wait("q('#worker-composer-preview > ul > li:nth-child(2) > ul > li')?.textContent === 'nested'")
        await self.click("#worker-btn-composer-preview")

        self.set_reply("First completed Go response.", hold=True)
        async with self.websocket() as ws:
            await self.click("#worker-btn-send")
            await self.wait("q('.role-user .md-body > ul > li:nth-child(2) > ul > li')?.textContent === 'nested'")
            await self.wait("q('.msg-wrap.is-streaming .msg-bubble')?.textContent === 'Live fixture is streaming.'")
            (self.root / "release").touch()
            done = await self.event(ws, "message.done", lambda d: d["thread_id"] == worker)
            first_read = await self.event(ws, "thread.read", lambda d: d["last_read_message_id"] == done["message"]["id"])
            self.assertTrue(first_read["read_watermark_set"])

        detail = self.api(thread_path)
        first_user, first_reply = detail["messages"]
        self.assertEqual(first_user["content"], prompt)
        self.assertEqual(first_reply["content"], "First completed Go response.")
        self.assertEqual(first_reply["status"], "done")
        self.assertEqual(detail["thread"]["last_read_message_id"], first_reply["id"])
        self.assertEqual(detail["previous_message_id"], "")

        reading = "\n\n".join(f"Read this paragraph before continuing. Paragraph {i}." for i in range(55))
        self.set_reply(reading, hold=True)
        await self.fill("#worker-composer-input", "Send an unread update")
        await self.click("#worker-btn-send")
        await self.wait("q('.msg-wrap.is-streaming .msg-bubble')?.textContent === 'Live fixture is streaming.'")
        await self.click("#btn-close-worker-pane")
        await self.wait(f"location.hash === '#thread/{coord}'")
        (self.root / "release").touch()
        await self.wait(f"q(\"{row} .unread-badge\")?.textContent === '1'")
        self.assertEqual(self.api(thread_path)["messages"][-1]["content"], reading)
        self.set_reply("Final background reply.")
        async with self.websocket() as ws:
            await self.forward_unread_note(ws, coord, worker, "A second background note")
            last = (await self.event(ws, "message.done", lambda d: d["thread_id"] == worker))["message"]
        await self.wait(f"q(\"{row} .unread-badge\")?.textContent === '2'")
        await self.click(row)
        await self.wait("q('.unread-divider-pill > span')?.textContent === 'New'")
        await self.toggle_language()
        await self.wait("q('.unread-divider-pill > span')?.textContent === '新'")
        await self.wait("""Math.abs(q('.unread-divider').getBoundingClientRect().top -
            q('#worker-messages-container').getBoundingClientRect().top - 24) <= 2""")
        self.assertEqual(self.api(thread_path)["thread"]["unread_count"], 2)

        async with self.websocket() as ws:
            await self.click("#worker-btn-scroll-bottom")
            cleared = await self.event(ws, "thread.read", lambda d: d["thread_id"] == worker and d["unread_count"] == 0)
            self.assertEqual(cleared["last_read_message_id"], last["id"])
            await self.wait(f"!q(\"{row} .unread-badge\")")

            # A watermark before the first message is an explicit empty ID.
            first = f"[data-msg-id='{first_user['id']}']"
            await self.mark_unread_from(first)
            marked = await self.event(ws, "thread.read", lambda d: d["thread_id"] == worker and d["unread_count"] == 4)
            self.assertEqual(marked["last_read_message_id"], "")
            self.assertTrue(marked["read_watermark_set"])
            await self.wait(f"q(\"{row} .unread-badge\")?.textContent === '4'")

        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok') && q('.unread-divider-pill > span')?.textContent === '新'")
        self.assertEqual(
            await self.cdp.eval_js("document.querySelector('.unread-divider').nextElementSibling.dataset.msgId"),
            first_user["id"],
        )
        detail = self.api(thread_path)
        self.assertEqual(detail["thread"]["last_read_message_id"], "")
        self.assertEqual(detail["thread"]["unread_count"], 4)
        self.assertIs(detail["thread"]["read_watermark_set"], True)

    async def test_scrolled_active_send_follows_accepted_reply_before_post_resolves(self):
        await self.check_accepted_send_follows_before_http_ack(1440, 900)

    async def test_mobile_multiline_send_follows_accepted_reply_before_post_resolves(self):
        await self.check_accepted_send_follows_before_http_ack(390, 844, mobile=True)

    async def check_accepted_send_follows_before_http_ack(self, width, height, *, mobile=False):
        tid = await self.open_long_read_conversation(width, height, mobile=mobile)
        path = f"/api/threads/{tid}/messages"
        await self.scroll_chat_to(0)
        await self.visible("#btn-scroll-bottom")

        # Let the real POST reach Go and let its WebSocket events through.
        # Hold only the browser's fetch promise so the ordering cannot race.
        await self.cdp.eval_js(f"""(() => {{
            const fetch = window.fetch.bind(window);
            const release = new Promise(resolve => window.releaseSendResponse = resolve);
            window.fetch = async (input, options) => {{
                const response = await fetch(input, options);
                const path = new URL(input instanceof Request ? input.url : input, location.href).pathname;
                if (path === {json.dumps(path)} && (options?.method ?? input.method) === 'POST') {{
                    window.heldSendResponseStatus = response.status;
                    await release;
                }}
                return response;
            }};
        }})()""")
        self.set_reply("The follow-up finished.", hold=True)
        await self.fill("#composer-input", "Send while reading the start.\nThis is the second line.")
        if mobile:
            await self.cdp.eval_js("""
                Object.defineProperty(visualViewport, 'height', {configurable: true, value: 430});
                visualViewport.dispatchEvent(new Event('resize'));
            """)
        async with self.websocket() as ws:
            await self.click("#btn-send", touch=mobile)
            if mobile:
                await self.cdp.eval_js("""
                    delete visualViewport.height;
                    visualViewport.dispatchEvent(new Event('resize'));
                """)
            created = await self.event(ws, "message.created", lambda data: (
                data["thread_id"] == tid and data["message"]["role"] == "assistant"
            ))
            assistant_id = created["message"]["id"]
            await self.wait("window.heldSendResponseStatus === 200 && q('.msg-wrap.is-streaming')")
            self.assertEqual(await self.cdp.eval_js("""[
                document.querySelector('#btn-send').disabled,
                document.querySelector('.msg-wrap.is-streaming').dataset.msgId,
                !!document.querySelector('.unread-divider'),
            ]"""), [True, assistant_id, False])
            await self.assert_sent_bubble_at_bottom()
            await self.cdp.eval_js("window.releaseSendResponse()")
            await self.wait("val('#composer-input') === '' && !q('#btn-scroll-bottom').checkVisibility()")
            (self.root / "release").touch()
            done = await self.event(ws, "message.done", lambda data: data["message"]["id"] == assistant_id)
            await self.event(ws, "thread.read", lambda data: data["last_read_message_id"] == assistant_id)
            self.assertEqual(done["message"]["content"], "The follow-up finished.")
        self.assertFalse(await self.cdp.eval_js("!!document.querySelector('.unread-divider')"))

    async def test_mobile_send_restores_history_if_another_client_makes_it_queue(self):
        tid = await self.open_long_read_conversation(390, 844, mobile=True, coordinator_running_mode="queue")
        path = f"/api/threads/{tid}/messages"
        await self.scroll_chat_to(0)
        await self.visible("#btn-scroll-bottom")
        await self.cdp.eval_js(f"""(() => {{
            const fetch = window.fetch.bind(window);
            window.fetch = async (url, options) => {{
                if (url === {json.dumps(path)} && options?.method === 'POST') {{
                    await new Promise(resolve => window.forwardQueuedSend = resolve);
                }}
                return fetch(url, options);
            }};
        }})()""")
        self.set_reply("The other client's turn.", hold=True)
        await self.fill("#composer-input", "Send from history")
        await self.click("#btn-send", touch=True)
        await self.wait("""window.forwardQueuedSend &&
            q('#messages-container').scrollHeight - q('#messages-container').clientHeight -
                q('#messages-container').scrollTop <= 1""")

        self.api(path, "POST", {"content": "Send from another client"})
        await self.wait("q('.msg-wrap.is-streaming') && q('#btn-stop')?.checkVisibility() && !q('#btn-steer').classList.contains('hidden')")
        await self.cdp.eval_js("window.forwardQueuedSend()")
        await self.wait("q('.queue-preview')?.textContent === 'Send from history' && "
                        "q('#messages-container').scrollTop === 0")
        await self.visible("#btn-scroll-bottom")
        (self.root / "release").touch()

    async def test_mobile_send_follows_reply_after_keyboard_dismissal(self):
        await self.verify_send_after_resize(390, 844, mobile=True)

    async def test_desktop_send_follows_reply_after_viewport_resize(self):
        await self.verify_send_after_resize(1440, 900)

    async def test_mobile_steer_follows_async_reply_after_keyboard_dismissal(self):
        await self.verify_send_after_resize(390, 844, mobile=True, steer=True)

    async def test_desktop_steer_follows_async_reply_after_viewport_resize(self):
        await self.verify_send_after_resize(1440, 900, steer=True)

    async def test_mobile_steer_does_not_pin_above_reply_when_transcript_grows(self):
        await self.verify_send_after_resize(390, 844, mobile=True, steer=True, grow_transcript=True)

    async def test_scroll_up_after_sending_leaves_short_reply_unread(self):
        await self.verify_send_after_resize(1440, 900, scroll_away=True)

    async def test_hidden_tab_during_send_leaves_short_reply_unread(self):
        await self.verify_send_after_resize(390, 844, mobile=True, hide_tab=True)

    async def test_scrolled_history_shows_automatic_divider_at_third_visible_arrival(self):
        project = self.new_project("Live unread threshold")
        coord = project["coordinator"]["id"]
        worker = self.api(f"/api/projects/{project['project']['id']}/threads", "POST", {
            "title": "Live unread worker", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        path = f"/api/threads/{worker}"
        self.seed_unread_transcript(worker, [
            ("msg_read_history", "assistant", "Earlier paragraph.\n\n" * 70, []),
        ])
        self.api(path + "/read", "POST", {"message_id": "msg_read_history"})
        await self.open(thread=worker)
        box = "#worker-messages-container"
        await self.visible(f"{box} [data-msg-id=msg_read_history]")
        await self.wheel_chat(-280, box)
        await self.visible("#worker-btn-scroll-bottom")
        (self.root / "pause-unread-stream").touch()
        self.set_reply("Second visible message.", hold=True, stream=True)

        async with self.websocket() as ws:
            first = await self.forward_unread_note(ws, coord, worker, "First visible message.")
            created = await self.event(ws, "message.created", lambda d: (
                d["thread_id"] == worker and d["message"]["role"] == "assistant"
            ))
            reply = f'{box} [data-msg-id={created["message"]["id"]}]'
            await self.visible(reply)
            divider = f"{box} .unread-divider"
            self.assertIsNone(await self.cdp.eval_js(f"document.querySelector({json.dumps(divider)})?.dataset.beforeMessage"))
            (self.root / "pause-unread-stream").unlink()
            await self.wait(f'q({json.dumps(reply + ".is-streaming .msg-bubble")})?.textContent === "Second visible message."')
            self.assertIsNone(await self.cdp.eval_js(f"document.querySelector({json.dumps(divider)})?.dataset.beforeMessage"))
            (self.root / "release").touch()
            await self.event(ws, "message.done", lambda d: d["thread_id"] == worker)
            self.set_reply("Fourth visible message.")
            (self.root / "pause-unread-stream").touch()
            await self.forward_unread_note(ws, coord, worker, "Third visible message.")
            await self.wait(f"q({json.dumps(divider)})?.dataset.beforeMessage === {json.dumps(first['id'])}")
            (self.root / "pause-unread-stream").unlink()
            await self.event(ws, "message.done", lambda d: d["thread_id"] == worker)
        self.assertEqual(self.api(path)["thread"]["unread_count"], 2)

    async def verify_send_after_resize(self, width, height, *, mobile=False, steer=False,
                                       grow_transcript=False, scroll_away=False, hide_tab=False):
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": """
            const ChatSocket = window.WebSocket;
            window.WebSocket = class extends ChatSocket {
                constructor(...args) {
                    super(...args);
                    window.chatSocket = this;
                }
            };
        """})
        tid = await self.open_long_read_conversation(width, height, mobile=mobile)
        thread = f"/api/threads/{tid}"
        path = thread + "/messages"
        if steer:
            (self.root / "tool-events.json").write_text(json.dumps([{
                "step_type": "tool", "step_index": 1, "state": "DONE",
                "tool_name": "read_file", "tool_info": {"parameters": {"Path": "docs/guide.md"}},
            }]))
            (self.root / "hold-tool-completion").touch()
            await self.fill("#composer-input", "Inspect the guide")
            await self.click("#btn-send", touch=mobile)
            await self.wait("q('.msg-wrap.is-streaming') && q('.activity-fold')")
            (self.root / "tool-events.json").unlink()
            (self.root / "hold-tool-completion").unlink()

        await self.cdp.eval_js(f"""(() => {{
            const box = document.querySelector('#messages-container');
            window.chatDividers = [];
            new MutationObserver(records => {{
                for (const record of records) {{
                    for (const node of record.addedNodes) {{
                        if (node.matches?.('.unread-divider')) window.chatDividers.push(node.dataset.beforeMessage);
                    }}
                }}
            }}).observe(box, {{childList: true, subtree: true}});
            const updateViewport = height => {{
                Object.defineProperty(visualViewport, 'height', {{configurable: true, value: height}});
                visualViewport.dispatchEvent(new Event('resize'));
            }};
            updateViewport({height - 240});
            window.dismissChatKeyboard = () => {{
                delete visualViewport.height;
                visualViewport.dispatchEvent(new Event('resize'));
            }};
            // Preserve real Go events, while explicitly controlling which side of
            // the browser's POST acknowledgement they are delivered on.
            const socket = window.chatSocket;
            const onmessage = socket.onmessage;
            const buffered = [];
            const deliver = event => {{
                const data = JSON.parse(event.data);
                if ({json.dumps(grow_transcript)} && data.type === 'message.created' &&
                    data.data.message.role === 'assistant') {{
                    // Model a transient clamp during reflow, followed by expansion
                    // of an earlier reply before scroll events run.
                    const earlierReply = box.querySelector('.msg-wrap.role-assistant');
                    const before = box.scrollHeight;
                    const top = box.scrollTop;
                    const app = document.documentElement;
                    const viewportHeight = app.style.getPropertyValue('--app-height');
                    app.style.setProperty('--app-height', (innerHeight + 120) + 'px');
                    void box.scrollTop;
                    app.style.setProperty('--app-height', viewportHeight);
                    earlierReply.style.minHeight = (earlierReply.offsetHeight + 160) + 'px';
                    window.chatReflow = [box.scrollTop < top, box.scrollHeight > before];
                }}
                onmessage.call(socket, event);
            }};
            let deferEvents = true;
            socket.onmessage = event => {{
                if (deferEvents) buffered.push(event);
                else deliver(event);
            }};
            window.releaseChatEvents = () => {{
                deferEvents = false;
                for (const event of buffered) deliver(event);
            }};
            const fetch = window.fetch.bind(window);
            window.fetch = async (url, options) => {{
                if (url !== {json.dumps(path)} || options?.method !== 'POST') return fetch(url, options);
                window.chatMode = JSON.parse(options.body).mode;
                await new Promise(resolve => window.submitChat = resolve);
                const response = await fetch(url, options);
                window.chatAction = (await response.clone().json()).action;
                return response;
            }};
        }})()""")
        await self.wait(
            f"q('#app').clientHeight === {height - 240} && "
            "q('#messages-container').scrollHeight - q('#messages-container').clientHeight - q('#messages-container').scrollTop <= 1"
        )
        if not (grow_transcript or scroll_away or hide_tab):
            # Start near the bottom, where the viewport growth will clamp the position.
            await self.wheel_chat(-90)
            await self.wait("""(() => {
                const box = q('#messages-container');
                return box.scrollHeight - box.clientHeight - box.scrollTop >= 85;
            })()""")
        await self.cdp.eval_js("window.chatTopBeforeSend = document.querySelector('#messages-container').scrollTop")
        self.set_reply("The new reply finished.", hold=True)
        prompt = "Use another source" if steer else "Answer a follow-up"
        await self.fill("#composer-input", prompt)
        await self.click("#btn-send", touch=mobile)
        await self.wait("window.submitChat")
        self.assertEqual(await self.cdp.eval_js("window.chatMode"), "steer" if steer else "auto")
        await self.cdp.eval_js("window.dismissChatKeyboard()")
        await self.wait(f"q('#app').clientHeight === {height}")
        await self.wait("q('#messages-container').scrollTop < window.chatTopBeforeSend")
        if scroll_away:
            await self.wheel_up_in_chat()
        if hide_tab:
            other_page = await self.cdp.send("Target.createTarget", {"url": "about:blank"})
            await self.cdp.send("Target.activateTarget", {"targetId": other_page["targetId"]})
            await self.wait("document.hidden")

        async with self.websocket() as ws:
            await self.cdp.eval_js("window.submitChat()")
            await self.wait(f"window.chatAction === {json.dumps('steered' if steer else 'started')} && "
                            "val('#composer-input') === ''")
            if steer:
                interrupted = await self.event(ws, "message.done", lambda d: d["thread_id"] == tid)
                self.assertEqual(interrupted["message"]["status"], "interrupted")
                self.assertEqual(len(interrupted["message"]["tool_calls"]), 1)
            user = await self.event(ws, "message.created", lambda d: (
                d["thread_id"] == tid and d["message"]["role"] == "user"
            ))
            self.assertEqual(user["message"]["content"], prompt)
            created = await self.event(ws, "message.created", lambda d: (
                d["thread_id"] == tid and d["message"]["role"] == "assistant"
            ))
            reply_id = created["message"]["id"]
            reply = f'[data-msg-id="{reply_id}"]'
            await self.cdp.eval_js("window.releaseChatEvents()")
            await self.wait(f"q({json.dumps(reply + '.is-streaming')})")
            if steer:
                interrupted_row = f'[data-msg-id="{interrupted["message"]["id"]}"]'
                self.assertIsNone(await self.cdp.eval_js(f"document.querySelector({json.dumps(interrupted_row)})?.dataset.msgId"))
            if grow_transcript:
                self.assertEqual(await self.cdp.eval_js("window.chatReflow"), [True, True])
            if scroll_away or hide_tab:
                self.assertFalse(await self.cdp.eval_js("!!document.querySelector('.unread-divider')"))
            else:
                await self.assert_chat_follows_bottom(reply_id)
            (self.root / "release").touch()
            await self.event(ws, "message.done", lambda d: d["message"]["id"] == reply_id)
            await self.wait(f"q({json.dumps(reply + ' .msg-bubble')})?.textContent === 'The new reply finished.'")
            if scroll_away or hide_tab:
                self.assertFalse(await self.cdp.eval_js("!!document.querySelector('.unread-divider')"))
                if scroll_away:
                    await self.visible("#btn-scroll-bottom")
                self.assertEqual(self.api(thread)["thread"]["unread_count"], 1)
            else:
                await self.assert_chat_follows_bottom(reply_id)
                await self.event(ws, "thread.read", lambda d: d["last_read_message_id"] == reply_id)

    async def assert_chat_follows_bottom(self, reply_id):
        divider = "window.chatDividers.at(0) ?? document.querySelector('.unread-divider')?.dataset.beforeMessage"
        check_divider = f"({divider}) ?? null"
        unexpected = await self.cdp.eval_js(check_divider)
        self.assertIsNone(unexpected, f"Unexpected divider above {unexpected} in the turn ending at {reply_id}")
        # A mobile viewport can still be settling in the frame that renders the reply.
        await self.wait("""(() => {
            const box = q('#messages-container');
            return box.scrollHeight - box.clientHeight - box.scrollTop <= 1;
        })()""")
        self.assertIsNone(await self.cdp.eval_js(check_divider))

    async def test_hover_toolbar_stays_inside_scroll_viewport(self):
        project = self.new_project("Hover toolbar edge")
        pid, cid = project["project"]["id"], project["coordinator"]["id"]
        wid = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Survey the chisel literature", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        origin = json.dumps({
            "delivery": {"binding_id": "bind_hb", "causal_id": "evt_hb", "conversation_id": "room_hb", "reply_to_id": "om_hb"},
            "source": {"conversation": {"id": "room_hb", "kind": "group", "title": "Luke、Sunny、老参"},
                       "message_ids": ["om_hb"], "sender": {"id": "ou_hb", "name": "Luke", "role": "owner"}},
        }, ensure_ascii=False)

        def attachment(tid, name, data):
            request = urllib.request.Request(
                f"{self.base}/api/projects/{pid}/uploads", data=data,
                headers={"X-Filename": name, "Content-Type": "application/octet-stream", "X-Thread-ID": tid,
                         **self.sso_headers},
            )
            with go_chrome_harness.HTTP.open(request, timeout=5) as response:
                return json.load(response)["attachment"]

        start = datetime.now(timezone.utc) - timedelta(minutes=30)
        rows = []
        for tid in (cid, wid):
            seq = iter(range(100))
            sfx = tid[-4:]

            def add(mid, role, content, *, origin_json="", reply="", atts=()):
                ts = (start + timedelta(seconds=next(seq))).isoformat().replace("+00:00", "Z")
                rows.append((f"{mid}_{sfx}", tid, role, "You" if role == "user" else "claude:sonnet",
                             content, ts, origin_json, reply, json.dumps(list(atts))))

            quote_assist = json.dumps({"message_id": f"hb_assist_{sfx}", "block_index": 1,
                                       "excerpt": "Second block.", "author_label": "Coordinator"})
            # The first message has the quote jump and a download button in its top-right corner.
            add("hb_first", "user", "Start from these notes.", reply=quote_assist,
                atts=[attachment(tid, "chisel-notes.txt", b"Chisel notes\n")])
            for i in range(4):
                add(f"hb_pre_u{i}", "user", f"Earlier question {i}.")
                add(f"hb_pre_a{i}", "assistant", f"Earlier answer {i}.\n\nSecond paragraph {i}.")
            add("hb_channel", "user", "@老参同志 根据上述信息做为 start，去做中国凿的 literature review，同时找到所有相关的出土文物，"
                "按照中国凿的大综述来做这个 survey work，力争全面、严谨又细致。", origin_json=origin)
            add("hb_assist", "assistant", "检查沿途各处岔路的标志和地图上的站点。" * 5 + "\n\nSecond block with more detail.\n\n- one\n- two")
            add("hb_quote", "user", "Expand the second block, please.", reply=json.dumps({
                "message_id": f"hb_assist_{sfx}", "block_index": 1, "excerpt": "Second block.",
                "author_label": "Coordinator"}))
            add("hb_att", "user", "Rubbings and the dig report.", atts=[
                attachment(tid, "rubbing-1.png", go_chrome_harness.solid_png(320, 200)),
                attachment(tid, "rubbing-2.png", go_chrome_harness.solid_png(200, 320)),
                attachment(tid, "dig-report.txt", b"Dig report\n"),
            ])
            for i in range(8):
                add(f"hb_post_u{i}", "user", f"Later question {i}.")
                add(f"hb_post_a{i}", "assistant", f"Later answer {i}.\n\nWith a second paragraph.")
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.executemany(
                "INSERT INTO messages(id, thread_id, role, author_label, content, tool_calls_json, status, created_at, "
                "channel_origin_json, reply_to_json, attachments_json) VALUES (?, ?, ?, ?, ?, '[]', 'done', ?, ?, ?, ?)", rows)
            for tid in (cid, wid):
                db.execute("UPDATE threads SET last_read_message_id = ?, unread_count = 0, read_watermark_set = 1 WHERE id = ?",
                           (f"hb_post_a7_{tid[-4:]}", tid))

        capture_dir = os.environ.get("TERRACE_CAPTURE_HOVER_TOOLBAR_DIR")
        if capture_dir:
            Path(capture_dir).mkdir(parents=True, exist_ok=True)

        async def capture(name):
            if capture_dir:
                await self.cdp.eval_js("new Promise(r => setTimeout(() => requestAnimationFrame(() => requestAnimationFrame(r)), 200))")
                shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
                (Path(capture_dir) / f"{name}.png").write_bytes(base64.b64decode(shot["data"]))

        # Wheel-scroll the row's top edge just under the pane header (a real
        # scroll, so the transcript stops following the latest message).
        async def pin_to_top(box_sel, row_sel):
            offset_js = f"""(() => {{
                const box = document.querySelector({json.dumps(box_sel)});
                const row = document.querySelector({json.dumps(row_sel)});
                return Math.round(box.scrollTop + row.getBoundingClientRect().top - box.getBoundingClientRect().top - 2);
            }})()"""
            for _ in range(4):
                target = await self.cdp.eval_js(offset_js)
                await self.scroll_chat_to(target, box_sel)
                await self.cdp.eval_js("new Promise(r => setTimeout(() => requestAnimationFrame(r), 150))")
                if abs(await self.cdp.eval_js(offset_js) - await self.cdp.eval_js(
                        f"document.querySelector({json.dumps(box_sel)}).scrollTop")) <= 1:
                    return
            self.fail(f"could not pin {row_sel} under the header")

        async def hover(point_sel):
            await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": 1, "y": 1})
            point = await self.cdp.eval_js(f"""(() => {{
                const r = document.querySelector({json.dumps(point_sel)}).getBoundingClientRect();
                return {{ x: Math.round(r.left + 24), y: Math.round(r.top + 10) }};
            }})()""")
            await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", **point})

        # The bar must be fully inside the scroll viewport and hit-testable, and every
        # clickable control in its message must still receive clicks at its centre and corners.
        def measure(box_sel, row_sel, host_sel, *, at_top=True):
            return f"""(() => {{
                const box = document.querySelector({json.dumps(box_sel)}).getBoundingClientRect();
                const row = document.querySelector({json.dumps(row_sel)});
                const host = document.querySelector({json.dumps(host_sel)});
                const barEl = host.querySelector(':scope > .block-hover-bar');
                const bar = barEl.getBoundingClientRect();
                const marker = getComputedStyle(host, '::before');
                const hit = document.elementFromPoint(bar.left + bar.width / 2, bar.top + bar.height / 2);
                const blocked = [...row.querySelectorAll('button, a[href], video')]
                    .filter(el => !el.closest('.block-hover-bar') && el.checkVisibility())
                    .filter(el => {{
                        const r = el.getBoundingClientRect();
                        if (r.bottom <= box.top || r.top >= box.bottom) return false;
                        const pts = [[r.left + r.width / 2, r.top + r.height / 2], [r.left + 3, r.top + 3],
                                     [r.right - 3, r.top + 3], [r.left + 3, r.bottom - 3], [r.right - 3, r.bottom - 3]];
                        return pts.some(([x, y]) => y > box.top && y < box.bottom
                            && document.elementFromPoint(x, y)?.closest('.block-hover-bar'));
                    }})
                    .map(el => el.className || el.tagName);
                return {{
                    rowAtTop: {'true' if at_top else 'false'} ? Math.abs(row.getBoundingClientRect().top - box.top - 2) <= 2 : true,
                    shown: Number(getComputedStyle(barEl).opacity) > 0.9 && getComputedStyle(barEl).visibility === 'visible',
                    inside: bar.top >= box.top - 0.5 && bar.bottom <= box.bottom + 0.5
                        && bar.left >= box.left - 0.5 && bar.right <= box.right + 0.5,
                    hit: barEl.contains(hit),
                    clearsBlock: !host.matches('.md-block') || bar.top >= host.getBoundingClientRect().bottom,
                    markerFits: !host.matches('.md-block') || (marker.content !== 'none' &&
                        host.getBoundingClientRect().left + parseFloat(marker.left) >= box.left &&
                        parseFloat(marker.left) + parseFloat(marker.width) < 0),
                    blocked,
                    bar: [bar.left, bar.top, bar.right, bar.bottom].map(Math.round),
                    box: [box.left, box.top, box.right, box.bottom].map(Math.round),
                }};
            }})()"""

        def ok(result):
            return (result["rowAtTop"] and result["shown"] and result["inside"] and
                    result["hit"] and result["clearsBlock"] and result["markerFits"] and not result["blocked"])

        targets = [
            ("channel", "hb_channel", "> .msg-bubble"),
            ("quote", "hb_quote", "> .msg-bubble"),
            ("attach", "hb_att", "> .msg-bubble"),
            ("assistant", "hb_assist", ".md-block[data-block-idx='0']"),
        ]
        failures = []
        for name, width, height, theme, notes in [("w1440-light", 1440, 900, "light", False),
                                                  ("w2560-dark", 2560, 1440, "dark", True)]:
            await self.cdp.send("Emulation.setEmulatedMedia", {
                "features": [{"name": "prefers-color-scheme", "value": theme}],
            })
            await self.open(width, height, thread=wid)
            # Re-applying the viewport drops (hover: hover) on the live document; reload to restore it.
            await self.cdp.reload()
            await self.wait(f"matchMedia('(hover: hover)').matches && q('#conn-dot.ok') && !q('#app').dataset.projectLoad && "
                            f"q('#worker-pane').checkVisibility() && q('#worker-pane [data-msg-id=hb_post_a7_{wid[-4:]}]') && "
                            f"q('#coordinator-pane [data-msg-id=hb_post_a7_{cid[-4:]}]')")
            if notes:
                await self.click("#btn-toggle-notes")
                await self.wait("q('#notes-pane').checkVisibility()")
            for pane, box_sel, tid in [("coord", "#messages-container", cid), ("worker", "#worker-messages-container", wid)]:
                for kind, mid, inner in targets:
                    row = f"{box_sel} [data-msg-id={mid}_{tid[-4:]}]"
                    host_sel = row if kind != "assistant" else f"{row} {inner}"
                    point_sel = f"{row} {inner}" if kind != "assistant" else f"{host_sel} p"
                    await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": 1, "y": 1})
                    await pin_to_top(box_sel, row)
                    await hover(point_sel)
                    await self.wait(f"Number(getComputedStyle(q({json.dumps(host_sel + ' > .block-hover-bar')})).opacity) > 0.9")
                    await capture(f"{name}-{pane}-{kind}")
                    result = await self.cdp.eval_js(measure(box_sel, row, host_sel))
                    if not ok(result):
                        failures.append((name, pane, kind, result))
                # The very first message, with the transcript scrolled to the top.
                row = f"{box_sel} [data-msg-id=hb_first_{tid[-4:]}]"
                await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": 1, "y": 1})
                await self.scroll_chat_to(0, box_sel)
                await self.wait(f"q({json.dumps(box_sel)}).scrollTop === 0")
                await hover(f"{row} > .msg-bubble")
                await self.wait(f"Number(getComputedStyle(q({json.dumps(row + ' > .block-hover-bar')})).opacity) > 0.9")
                await capture(f"{name}-{pane}-first")
                result = await self.cdp.eval_js(measure(box_sel, row, row, at_top=False))
                if not ok(result):
                    failures.append((name, pane, "first", result))
            if notes:
                await self.click("#btn-toggle-notes")
                await self.wait("!q('#notes-pane').checkVisibility()")

        # The moved bar still works: Reply on the top channel message quotes it.
        row = f"#messages-container [data-msg-id=hb_channel_{cid[-4:]}]"
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": 1, "y": 1})
        await pin_to_top("#messages-container", row)
        await hover(f"{row} > .msg-bubble")
        await self.click(f"{row} > .block-hover-bar .block-reply-btn")
        await self.wait("!q('#composer-reply-bar').classList.contains('hidden') && "
                        "q('#composer-reply-bar').textContent.includes('literature review')")
        await self.click("#composer-reply-bar .composer-reply-cancel")
        await self.wait("q('#composer-reply-bar').classList.contains('hidden')")

        # Keyboard focus keeps the bar shown. Scrolled out of view it must hide instead of
        # sticking under the header, even after the pointer left the list, and come back on return.
        row = f"#messages-container [data-msg-id=hb_quote_{cid[-4:]}]"
        bar_js = f"document.querySelector({json.dumps(row + ' > .block-hover-bar')})"
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": 1, "y": 1})
        await pin_to_top("#messages-container", row)
        await self.cdp.eval_js(f"document.querySelector({json.dumps(row + ' .msg-reply-quote')}).focus()")
        await self.wait(f"Number(getComputedStyle({bar_js}).opacity) > 0.9")
        focused = await self.cdp.eval_js(measure("#messages-container", row, row))
        if not ok(focused):
            failures.append(("focus", "coord", "in-view", focused))
        stuck_js = f"""(() => {{
            const box = document.querySelector('#messages-container').getBoundingClientRect();
            const row = document.querySelector({json.dumps(row)}).getBoundingClientRect();
            const bar = {bar_js};
            const r = bar.getBoundingClientRect();
            const visible = Number(getComputedStyle(bar).opacity) > 0.1 && getComputedStyle(bar).visibility === 'visible';
            return {{ rowAbove: row.bottom < box.top, focusWithin: document.querySelector({json.dumps(row)}).matches(':focus-within'),
                      stuck: visible && r.bottom > box.top && r.top < box.bottom }};
        }})()"""
        # Keyboard-scroll the focused message out of view with the pointer outside the list.
        for _ in range(40):
            if (await self.cdp.eval_js(stuck_js))["rowAbove"]:
                break
            for kind in ("rawKeyDown", "keyUp"):
                await self.cdp.send("Input.dispatchKeyEvent", {
                    "type": kind, "key": "ArrowDown", "code": "ArrowDown", "windowsVirtualKeyCode": 40,
                })
            await self.cdp.eval_js("new Promise(r => setTimeout(r, 120))")
        await self.cdp.eval_js("new Promise(r => setTimeout(r, 300))")
        await capture("focus-scrolled-away")
        away = await self.cdp.eval_js(stuck_js)
        if not (away["rowAbove"] and away["focusWithin"] and not away["stuck"]):
            failures.append(("focus", "coord", "scrolled-away", away))
        await pin_to_top("#messages-container", row)
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": 1, "y": 1})
        back = await self.cdp.eval_js(measure("#messages-container", row, row))
        if not ok(back):
            failures.append(("focus", "coord", "back-in-view", back))
        await self.cdp.eval_js("document.activeElement.blur()")

        # Mobile keeps the tap-to-show bar inside the viewport.
        await self.cdp.send("Emulation.setEmulatedMedia", {
            "features": [{"name": "prefers-color-scheme", "value": "dark"}],
        })
        await self.open(390, 844, mobile=True, thread=cid)
        row = f"#messages-container [data-msg-id=hb_channel_{cid[-4:]}]"
        await self.wait(f"q({json.dumps(row)})")
        await pin_to_top("#messages-container", row)
        tap = await self.cdp.eval_js(f"""(() => {{
            const r = document.querySelector({json.dumps(row + ' > .msg-bubble')}).getBoundingClientRect();
            return {{ x: Math.round(r.left + 24), y: Math.round(r.top + 12) }};
        }})()""")
        await self.touch("Start", (tap["x"], tap["y"]))
        await self.touch("End")
        await self.wait(f"q({json.dumps(row + '.block-active')}) && "
                        f"Number(getComputedStyle(q({json.dumps(row + ' > .block-hover-bar')})).opacity) > 0.9")
        await capture("mobile-dark-coord-channel")
        result = await self.cdp.eval_js(measure("#messages-container", row, row, at_top=False))
        if not (result["shown"] and result["inside"] and result["hit"]):
            failures.append(("mobile", "coord", "channel", result))
        self.assertEqual(failures, [], json.dumps(failures, indent=1))

    async def test_block_partition_quote_reply_and_date_dividers(self):
        project = self.new_project("Block Quote Reply")
        pid = project["project"]["id"]
        cid = project["coordinator"]["id"]
        wid = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Run the sample import benchmark",
            "workspace_mode": "shared",
            "auto_start": False,
        })["thread"]["id"]

        now_local = datetime.now().astimezone()
        today_start = now_local.replace(hour=0, minute=0, second=0, microsecond=0)
        ts_old = (now_local - timedelta(days=3)).astimezone(timezone.utc).isoformat().replace("+00:00", "Z")
        ts_yest = (now_local - timedelta(days=1)).astimezone(timezone.utc).isoformat().replace("+00:00", "Z")
        ts_today_1 = max(today_start + timedelta(seconds=5), now_local - timedelta(minutes=8)).astimezone(timezone.utc).isoformat().replace("+00:00", "Z")
        ts_today_2 = max(today_start + timedelta(seconds=10), now_local - timedelta(minutes=4)).astimezone(timezone.utc).isoformat().replace("+00:00", "Z")
        ts_worker = max(today_start + timedelta(seconds=15), now_local - timedelta(minutes=2)).astimezone(timezone.utc).isoformat().replace("+00:00", "Z")

        multi_block_md = (
            "另开一条线程，用两组示例数据复查导入速度并记录处理时间。\n\n"
            "复查开始前需要你确认测试资源：先用一台临时测试机跑第一组示例数据，再用同样的设置跑第二组。"
            "如果第二组的数据量更大，就按批次导入并分别计时。完成后清理临时文件。\n\n"
            "- 测试路径：./sample-input\n"
            "- 重复次数：3 次\n\n"
            "```bash\ndemo-import --input ./sample-input --repeat 3\n```"
        )
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.executemany(
                "INSERT INTO messages(id, thread_id, role, author_label, content, tool_calls_json, status, created_at) "
                "VALUES (?, ?, ?, ?, ?, ?, 'done', ?)",
                [
                    ("msg_old_u", cid, "user", "You", "先把三个对比视频整理一下。", "[]", ts_old),
                    ("msg_yest_a", cid, "assistant", "claude:sonnet",
                     "三个示例视频和验证报告都发在这条线程里了。第一个演示了成功的导入。\n\n"
                     "打开和关闭进度提示的对比视频也发在这条线程里了。", "[]", ts_yest),
                    ("msg_today_multi", cid, "assistant", "claude:sonnet", multi_block_md, "[]", ts_today_1),
                    ("msg_today_stream", cid, "assistant", "claude:sonnet", "Streaming paragraph...", "[]", ts_today_2),
                    ("msg_worker_a", wid, "assistant", "claude:sonnet",
                     "Worker paragraph zero.\n\nWorker paragraph one for split-pane isolation check.", "[]", ts_worker),
                ],
            )
            db.execute("UPDATE messages SET status = 'streaming' WHERE id = 'msg_today_stream'")
            db.execute("UPDATE threads SET status='running' WHERE id=?", (cid,))
            db.execute("UPDATE threads SET last_read_message_id = 'msg_today_multi', unread_count = 0, read_watermark_set = 1 WHERE id = ?", (cid,))
            db.execute("UPDATE threads SET last_read_message_id = 'msg_worker_a', unread_count = 0, read_watermark_set = 1 WHERE id = ?", (wid,))

        await self.cdp.send("Emulation.setEmulatedMedia", {
            "features": [{"name": "prefers-color-scheme", "value": "dark"}],
        })
        await self.open(1440, 900, mobile=False, thread=cid)
        await self.wait("q('[data-message-id=msg_today_multi] .md-block[data-block-idx=\"3\"]')")

        # 1. Verify date dividers across days, block partitioning, and zero hover bar on streaming message.
        initial = await self.cdp.eval_js("""(() => {
            const dividers = [...document.querySelectorAll('#coordinator-pane .date-divider')].map(el => el.textContent.trim());
            const multi = document.querySelector('[data-message-id=msg_today_multi]');
            const blocks = [...multi.querySelectorAll(':scope > .msg-bubble > .md-block')];
            const streamMsg = document.querySelector('[data-message-id=msg_today_stream]');
            return {
                dividers,
                blockIndices: blocks.map(b => Number(b.dataset.blockIdx)),
                blockBarCount: blocks.filter(b => b.querySelector(':scope > .block-hover-bar')).length,
                streamBarCount: streamMsg.querySelectorAll('.block-hover-bar').length,
                footerDuplicateCopyCount: multi.querySelectorAll('.msg-hover-footer .msg-copy-btn').length,
            };
        })()""")
        self.assertEqual(initial["dividers"], ["Yesterday", "Today"], initial)
        self.assertEqual(initial["blockIndices"], [0, 1, 2, 3], initial)
        self.assertEqual(initial["blockBarCount"], 4, initial)
        self.assertEqual(initial["streamBarCount"], 0, initial)
        self.assertEqual(initial["footerDuplicateCopyCount"], 0, initial)

        # Remove streaming fixture row so user send triggers normal live reply cleanly.
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.execute("DELETE FROM messages WHERE id = 'msg_today_stream'")
            db.execute("UPDATE threads SET status='idle' WHERE id=?", (cid,))
        await self.cdp.reload()
        await self.wait("q('[data-message-id=msg_today_multi] .md-block[data-block-idx=\"3\"]') && !q('[data-message-id=msg_today_stream]')")

        capture_dir = os.environ.get("TERRACE_CAPTURE_BLOCK_UI_DIR")
        if capture_dir:
            Path(capture_dir).mkdir(parents=True, exist_ok=True)

        # 2. Independent block hover on block 0 vs block 1, no overlap with code copy btn or footer.
        b0x, b0y = await self.point_inside("[data-message-id=msg_today_multi] .md-block[data-block-idx='0'] p")
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": b0x, "y": b0y})
        await self.wait(
            "Number(getComputedStyle(q('[data-message-id=msg_today_multi] .md-block[data-block-idx=\"0\"] > .block-hover-bar')).opacity) > 0.9 && "
            "Number(getComputedStyle(q('[data-message-id=msg_today_multi] .md-block[data-block-idx=\"1\"] > .block-hover-bar')).opacity) < 0.1"
        )

        b1x, b1y = await self.point_inside("[data-message-id=msg_today_multi] .md-block[data-block-idx='1'] p")
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": b1x, "y": b1y})
        await self.wait(
            "Number(getComputedStyle(q('[data-message-id=msg_today_multi] .md-block[data-block-idx=\"1\"] > .block-hover-bar')).opacity) > 0.9 && "
            "Number(getComputedStyle(q('[data-message-id=msg_today_multi] .md-block[data-block-idx=\"0\"] > .block-hover-bar')).opacity) < 0.1"
        )
        if capture_dir:
            shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (Path(capture_dir) / "desktop-dark-block-hover.png").write_bytes(base64.b64decode(shot["data"]))

        # Verify code block (idx 3) hover bar does not overlap .copy-code-btn inside <pre>.
        b3x, b3y = await self.point_inside("[data-message-id=msg_today_multi] .md-block[data-block-idx='3'] pre")
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": b3x, "y": b3y})
        await self.wait("Number(getComputedStyle(q('[data-message-id=msg_today_multi] .md-block[data-block-idx=\"3\"] > .block-hover-bar')).opacity) > 0.9")
        code_geom = await self.cdp.eval_js("""(() => {
            const overlaps = (a, b) => !(a.right <= b.left + 0.5 || a.left >= b.right - 0.5 || a.bottom <= b.top + 0.5 || a.top >= b.bottom - 0.5);
            const blk = document.querySelector('[data-message-id=msg_today_multi] .md-block[data-block-idx="3"]');
            const bar = blk.querySelector(':scope > .block-hover-bar').getBoundingClientRect();
            const copyCode = blk.querySelector('.copy-code-btn').getBoundingClientRect();
            return { overlapsCodeCopy: overlaps(bar, copyCode) };
        })()""")
        self.assertFalse(code_geom["overlapsCodeCopy"], code_geom)

        # 3. Copy block copies ONLY block 1 plain text; More menu Copy full message copies full Markdown.
        await self.cdp.eval_js("""(() => {
            window.__clips = [];
            Object.defineProperty(navigator, 'clipboard', {
                configurable: true,
                value: { writeText: async (txt) => { window.__clips.push(txt); } },
            });
        })()""")
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": b1x, "y": b1y})
        await self.wait("Number(getComputedStyle(q('[data-message-id=msg_today_multi] .md-block[data-block-idx=\"1\"] > .block-hover-bar')).opacity) > 0.9")
        await self.click("[data-message-id=msg_today_multi] .md-block[data-block-idx='1'] .block-copy-btn")
        await self.wait("window.__clips.length === 1")
        block_copied = await self.cdp.eval_js("window.__clips[0]")
        self.assertIn("测试资源", block_copied)
        self.assertNotIn("另开一条线程", block_copied)

        await self.click("[data-message-id=msg_today_multi] .md-block[data-block-idx='1'] .block-more-btn")
        await self.wait("q('.block-more-menu:not(.hidden) .block-more-copy-full')")
        await self.click(".block-more-menu .block-more-copy-full")
        await self.wait("window.__clips.length === 2")
        full_copied = await self.cdp.eval_js("window.__clips[1]")
        self.assertIn("另开一条线程", full_copied)
        self.assertIn("demo-import --input", full_copied)

        # 4. Click Reply on block 1 -> Composer reply bar appears -> Esc cancels -> Re-click Reply -> Send & inspect POST payload!
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": b1x, "y": b1y})
        await self.wait("Number(getComputedStyle(q('[data-message-id=msg_today_multi] .md-block[data-block-idx=\"1\"] > .block-hover-bar')).opacity) > 0.9")
        await self.click("[data-message-id=msg_today_multi] .md-block[data-block-idx='1'] .block-reply-btn")
        await self.wait(
            "!q('#coordinator-pane .composer-reply-bar').classList.contains('hidden') && "
            "document.activeElement === q('#coordinator-pane .composer-input')"
        )
        # Pressing Esc while focused in composer input cancels the reply target.
        await self.cdp.send("Input.dispatchKeyEvent", {"type": "keyDown", "key": "Escape", "code": "Escape"})
        await self.cdp.send("Input.dispatchKeyEvent", {"type": "keyUp", "key": "Escape", "code": "Escape"})
        await self.wait("q('#coordinator-pane .composer-reply-bar').classList.contains('hidden')")

        # Re-select block 1 as quote target and verify Coordinator vs Worker pane reply target isolation!
        await self.click("[data-message-id=msg_today_multi] .md-block[data-block-idx='1'] .block-reply-btn")
        await self.wait("!q('#coordinator-pane .composer-reply-bar').classList.contains('hidden')")
        await self.click(f'[data-thread-id="{wid}"]')
        await self.wait("q('#worker-pane')?.checkVisibility() && q('#worker-pane [data-message-id=msg_worker_a] .md-block[data-block-idx=\"1\"]')")
        isolation = await self.cdp.eval_js("""(() => ({
            coordHidden: document.querySelector('#coordinator-pane .composer-reply-bar').classList.contains('hidden'),
            workerHidden: document.querySelector('#worker-pane .composer-reply-bar').classList.contains('hidden'),
        }))()""")
        self.assertFalse(isolation["coordHidden"], isolation)
        self.assertTrue(isolation["workerHidden"], isolation)

        # Set a separate reply target on Worker pane too and verify both panes keep independent quotes.
        await self.cdp.eval_js("document.querySelector('#worker-pane [data-message-id=msg_worker_a] .md-block[data-block-idx=\"1\"] .block-reply-btn').click()")
        await self.wait("!q('#worker-pane .composer-reply-bar').classList.contains('hidden')")
        both_bars = await self.cdp.eval_js("""(() => ({
            coordText: document.querySelector('#coordinator-pane .composer-reply-bar .composer-reply-excerpt')?.textContent || '',
            workerText: document.querySelector('#worker-pane .composer-reply-bar .composer-reply-excerpt')?.textContent || '',
        }))()""")
        self.assertIn("测试资源", both_bars["coordText"])
        self.assertIn("Worker paragraph one", both_bars["workerText"])

        if capture_dir:
            shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (Path(capture_dir) / "desktop-dark-composer-reply-bar.png").write_bytes(base64.b64decode(shot["data"]))

        # Close worker pane back to Coordinator, intercept POST body, send "同意", verify request payload + curved quote header!
        await self.click("#btn-close-worker-pane")
        await self.wait("!q('#worker-pane')?.checkVisibility()")
        await self.cdp.eval_js("""(() => {
            window.__sentBodies = [];
            const origFetch = window.fetch.bind(window);
            window.fetch = async (url, opts) => {
                if (String(url).includes('/messages') && opts?.method === 'POST') {
                    window.__sentBodies.push(JSON.parse(opts.body));
                }
                return origFetch(url, opts);
            };
        })()""")
        await self.fill("#coordinator-pane .composer-input", "同意")
        await self.click("#coordinator-pane #btn-send")
        await self.wait(
            "window.__sentBodies.length === 1 && "
            "q('#coordinator-pane .composer-reply-bar').classList.contains('hidden') && "
            "q('#coordinator-pane .msg-wrap.role-user .msg-reply-quote svg.msg-reply-arc')"
        )
        sent = await self.cdp.eval_js("window.__sentBodies[0]")
        self.assertEqual(sent["content"], "同意", sent)
        self.assertEqual(sent["reply_to"]["message_id"], "msg_today_multi", sent)
        self.assertEqual(sent["reply_to"]["block_index"], 1, sent)
        self.assertIn("测试资源", sent["reply_to"]["excerpt"], sent)

        # Wait for fake-agent turn to settle, verify curved quote header sits right-aligned above user bubble, click to jump & flash!
        await self.wait(
            "!q('#coordinator-pane .composer-box.is-running') && "
            "q('#coordinator-pane .message-list').textContent.includes('The Go fixture finished.') && "
            "q('#coordinator-pane .msg-wrap.role-user .msg-reply-quote')"
        )
        quote_geom = await self.cdp.eval_js("""(() => {
            const userWrap = [...document.querySelectorAll('#coordinator-pane .msg-wrap.role-user')].at(-1);
            const quote = userWrap.querySelector(':scope > .msg-reply-quote');
            const bubble = userWrap.querySelector(':scope > .msg-bubble');
            const qr = quote.getBoundingClientRect();
            const br = bubble.getBoundingClientRect();
            const wr = userWrap.getBoundingClientRect();
            return {
                aboveBubble: qr.bottom <= br.top + 2,
                rightAligned: Math.abs(qr.right - wr.right) <= 12,
                hasArcSvg: Boolean(quote.querySelector('svg.msg-reply-arc')),
                text: quote.textContent.trim(),
            };
        })()""")
        self.assertTrue(quote_geom["aboveBubble"], quote_geom)
        self.assertTrue(quote_geom["rightAligned"], quote_geom)
        self.assertTrue(quote_geom["hasArcSvg"], quote_geom)
        self.assertIn("测试资源", quote_geom["text"])

        if capture_dir:
            shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (Path(capture_dir) / "desktop-dark-quote-bubble.png").write_bytes(base64.b64decode(shot["data"]))

        # Click the curved quote header -> jumps to msg_today_multi block 1 and triggers .reply-jump-flash!
        await self.click("#coordinator-pane .msg-wrap.role-user .msg-reply-quote")
        await self.wait("q('[data-message-id=msg_today_multi] .md-block[data-block-idx=\"1\"].reply-jump-flash')")

        # Light theme capture for visual review!
        if capture_dir:
            await self.choose_theme("light", via_js=True)
            await self.wait("document.documentElement.dataset.theme === 'light'")
            b1x_now, b1y_now = await self.point_inside("[data-message-id=msg_today_multi] .md-block[data-block-idx='1'] p")
            await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": b1x_now, "y": b1y_now})
            await asyncio.sleep(0.2)
            shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (Path(capture_dir) / "desktop-light-block-and-quote.png").write_bytes(base64.b64decode(shot["data"]))
            await self.choose_theme("dark", via_js=True)
            await self.wait("document.documentElement.dataset.theme === 'dark'")

        # 5. Replying to a user bubble omits block_index in POST payload.
        await self.wait("!q('#coordinator-pane .composer-box.is-running')")
        await self.cdp.eval_js("document.querySelector('#coordinator-pane [data-message-id=msg_old_u] .block-reply-btn').click()")
        await self.wait("!q('#coordinator-pane .composer-reply-bar').classList.contains('hidden')")
        await self.fill("#coordinator-pane .composer-input", "User bubble quote check")
        await self.click("#coordinator-pane #btn-send")
        await self.wait("window.__sentBodies.length === 2")
        sent_user_reply = await self.cdp.eval_js("window.__sentBodies[1]")
        self.assertEqual(sent_user_reply["reply_to"]["message_id"], "msg_old_u", sent_user_reply)
        self.assertNotIn("block_index", sent_user_reply["reply_to"], sent_user_reply)
        await self.wait("!q('#coordinator-pane .composer-box.is-running')")

        # 5b. Verify real Migration 19 backend reply_to persistence via REST API and across cold reload (no localStorage).
        thread_state = self.api(f"/api/threads/{cid}")
        persisted_replies = [m for m in thread_state["messages"] if m["role"] == "user" and m.get("reply_to")]
        self.assertEqual(len(persisted_replies), 2, persisted_replies)
        block_reply_msg = next(m for m in persisted_replies if m["content"] == "同意")
        self.assertEqual(block_reply_msg["reply_to"]["message_id"], "msg_today_multi", block_reply_msg)
        self.assertEqual(block_reply_msg["reply_to"]["block_index"], 1, block_reply_msg)
        self.assertIn("测试资源", block_reply_msg["reply_to"]["excerpt"], block_reply_msg)
        self.assertEqual(block_reply_msg["reply_to"]["author_label"], "claude:sonnet", block_reply_msg)
        user_reply_msg = next(m for m in persisted_replies if m["content"] == "User bubble quote check")
        self.assertEqual(user_reply_msg["reply_to"]["message_id"], "msg_old_u", user_reply_msg)
        self.assertNotIn("block_index", user_reply_msg["reply_to"], user_reply_msg)
        self.assertEqual(user_reply_msg["reply_to"]["author_label"], "You", user_reply_msg)

        block_reply_id_js = json.dumps(block_reply_msg["id"])
        user_reply_id_js = json.dumps(user_reply_msg["id"])
        await self.cdp.eval_js("localStorage.clear()")
        await self.cdp.reload()
        await self.wait(
            f"q('[data-message-id=' + {block_reply_id_js} + '] > .msg-reply-quote') && "
            f"q('[data-message-id=' + {user_reply_id_js} + '] > .msg-reply-quote')"
        )
        reloaded_quotes = await self.cdp.eval_js(f"""(() => {{
            const bq = document.querySelector('[data-message-id=' + {block_reply_id_js} + '] > .msg-reply-quote');
            const uq = document.querySelector('[data-message-id=' + {user_reply_id_js} + '] > .msg-reply-quote');
            return {{
                blockReplyMsgId: bq?.dataset.replyMessageId,
                blockReplyIdx: bq?.dataset.replyBlockIdx,
                blockReplyText: bq?.textContent.trim(),
                userReplyMsgId: uq?.dataset.replyMessageId,
                userReplyIdx: uq?.dataset.replyBlockIdx ?? null,
                userReplyText: uq?.textContent.trim(),
            }};
        }})()""")
        self.assertEqual(reloaded_quotes["blockReplyMsgId"], "msg_today_multi", reloaded_quotes)
        self.assertEqual(reloaded_quotes["blockReplyIdx"], "1", reloaded_quotes)
        self.assertIn("测试资源", reloaded_quotes["blockReplyText"], reloaded_quotes)
        self.assertEqual(reloaded_quotes["userReplyMsgId"], "msg_old_u", reloaded_quotes)
        self.assertIsNone(reloaded_quotes["userReplyIdx"], reloaded_quotes)
        self.assertIn("先把三个对比视频整理一下", reloaded_quotes["userReplyText"], reloaded_quotes)
        await self.click(f'[data-message-id="{block_reply_msg["id"]}"] > .msg-reply-quote')
        await self.wait("q('[data-message-id=msg_today_multi] .md-block[data-block-idx=\"1\"].reply-jump-flash')")

        # 6. Mobile 390x844 touch tap toggles .block-active and outside tap clears it with zero overflow.
        await self.open(390, 844, mobile=True, thread=cid)
        await self.wait("q('[data-message-id=msg_today_multi] .md-block[data-block-idx=\"1\"]')")
        await self.click("[data-message-id=msg_today_multi] .md-block[data-block-idx='1'] p", touch=True)
        await self.wait(
            "q('[data-message-id=msg_today_multi] .md-block[data-block-idx=\"1\"].block-active') && "
            "Number(getComputedStyle(q('[data-message-id=msg_today_multi] .md-block[data-block-idx=\"1\"] > .block-hover-bar')).opacity) > 0.9"
        )
        mobile_bar_bounds = await self.cdp.eval_js("""(() => {
            const box = document.querySelector('#coordinator-pane .messages-container').getBoundingClientRect();
            const bar = document.querySelector('[data-message-id=msg_today_multi] .md-block[data-block-idx="1"] > .block-hover-bar').getBoundingClientRect();
            return { insideTop: bar.top >= box.top - 1, insideBottom: bar.bottom <= box.bottom + 1 };
        })()""")
        self.assertTrue(mobile_bar_bounds["insideTop"] and mobile_bar_bounds["insideBottom"], mobile_bar_bounds)
        if capture_dir:
            shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (Path(capture_dir) / "mobile-dark-block-active.png").write_bytes(base64.b64decode(shot["data"]))
        await self.click("#coordinator-pane .date-divider", touch=True)
        await self.wait("!q('[data-message-id=msg_today_multi] .md-block.block-active')")
        overflow = await self.cdp.eval_js("document.documentElement.scrollWidth - document.documentElement.clientWidth")
        self.assertEqual(overflow, 0)

    async def test_markdown_katex_math_rendering_desktop_mobile_and_themes(self):
        project = self.new_project("Math Studio")
        pid = project["project"]["id"]
        coord = project["coordinator"]["id"]
        workspace = Path(project["project"]["workspace_path"])

        math_md = "\n".join([
            "下面用一组示例气象观测演示加权评分：",
            "",
            "1. **整理观测数据（`read_samples`）**：按小时汇总温度和降水，给第 $k$ 组观测生成一份向量 $x_k$。",
            "2. **计算样本得分（`score`）**：比较参考向量 $x_k$ 与 `sample` 中的观测向量 $x_t(n)$，先做 **L2 归一化**，再乘以参考权重。",
            "",
            r"$$\text{score}_{k,n} = \omega_k \cdot \langle x_k,\ x_t(n) \rangle$$",
            "这样就能看出第 $k$ 组观测的得分变化（评分表 `sample_scores`）。",
            "",
            "3. **更新汇总记录（`add_scores`）**：将第 $k$ 组分数乘以 `sample_weight[k]`，然后加到第 $n$ 小时的汇总中。",
            "",
            r"$$a_n \leftarrow a_n + \sum_k \text{score}_{k,n} \cdot p_k \cdot \text{sample\_weight}_k$$",
            "",
            r"> 引述公式（支持 `\[...\]` 与多行 `aligned`）：",
            r"> \[",
            r"> \begin{aligned}",
            r"> \mathcal{S}(z) &= \sum_{t=1}^{T} \sum_{k=1}^{K} \sum_{n=1}^{N} \text{weight}_{t,k} \cdot \bigl(\text{observed}_{t,k,n} - \text{average}_{t,n}\bigr)^2 \cdot p_{t,k} \cdot \text{hours}_{n} + \lambda \|z\|_2^2",
            r"> \end{aligned}",
            r"> \]",
            "",
            r"行内 \( \alpha + \beta \) 与安全边界：价格 \$100、范围 $5 to $10、区间 $10-$20、代码 `$HOME` 与 `$$raw$$`，另见 [equations.md](./equations.md)。",
            r"XSS 检查：$\href{javascript:alert(1)}{click}$。",
        ])
        (workspace / "equations.md").write_text(
            "# Notes\n\nInline $x_k$ and display:\n\n$$\\text{score}_{k,n} = \\omega_k \\cdot \\langle x_k,\\ x_t(n) \\rangle$$\n",
            encoding="utf-8",
        )

        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.execute(
                "INSERT INTO messages (id, thread_id, role, author_label, content, tool_calls_json, usage_json, status, created_at) "
                "VALUES (?, ?, ?, ?, ?, '[]', '{}', 'done', ?)",
                ("msg_math_user", coord, "user", "You", "请用数学公式解释观测得分 `score` 与 $x_k$。", "2026-11-24T12:00:00.000000+00:00"),
            )
            db.execute(
                "INSERT INTO messages (id, thread_id, role, author_label, content, tool_calls_json, usage_json, status, created_at) "
                "VALUES (?, ?, ?, ?, ?, '[]', '{}', 'done', ?)",
                ("msg_math_asst", coord, "assistant", "agy:mock", math_md, "2026-11-24T12:00:05.000000+00:00"),
            )
            db.execute(
                "UPDATE threads SET unread_count = 0, read_watermark_set = 1, last_read_message_id = 'msg_math_asst' WHERE id = ?",
                (coord,),
            )

        screenshot_dir = os.environ.get("TERRACE_MATH_SCREENSHOT_DIR")
        if screenshot_dir:
            Path(screenshot_dir).mkdir(parents=True, exist_ok=True)

        async def save_shot(name: str) -> None:
            if not screenshot_dir:
                return
            await self.cdp.eval_js("document.fonts.ready.then(() => true)")
            await asyncio.sleep(0.15)
            shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (Path(screenshot_dir) / f"{name}.png").write_bytes(base64.b64decode(shot["data"]))

        async def set_theme(theme: str) -> None:
            current = await self.cdp.eval_js("document.documentElement.dataset.theme")
            if current != theme:
                await self.choose_theme(theme, via_js=True)
                await self.wait(f"document.documentElement.dataset.theme === {json.dumps(theme)}")

        # 1. Desktop 1440x900: light + dark themes + Composer Preview + local-only network audit
        await self.open(1440, 900, mobile=False, thread=coord)
        await self.wait("document.querySelectorAll('[data-msg-id=msg_math_asst] .katex').length >= 10")
        await self.cdp.eval_js("document.fonts.ready.then(() => true)")
        await set_theme("light")

        desktop_metrics = await self.cdp.eval_js("""(() => {
            const msg = document.querySelector('[data-msg-id=msg_math_asst]');
            const katexEls = [...msg.querySelectorAll('.katex')];
            const blocks = [...msg.querySelectorAll('.md-math-block')];
            const inlines = [...msg.querySelectorAll('.md-math-inline')];
            const codes = [...msg.querySelectorAll('code')].map(c => c.textContent);
            const loadedFonts = [...document.fonts].filter(f => f.status === 'loaded').map(f => f.family);
            const nonZeroBoxes = katexEls.every(el => {
                const r = el.getBoundingClientRect();
                return r.width > 0 && r.height > 0;
            });
            const rawText = msg.textContent;
            const katexColor = getComputedStyle(katexEls[0]).color;
            return {
                katexCount: katexEls.length,
                blockCount: blocks.length,
                displayCount: msg.querySelectorAll('.katex-display').length,
                inlineCount: inlines.length,
                nonZeroBoxes,
                hasDataTex: blocks.every(b => Boolean(b.dataset.tex)),
                validBlocksHaveNoError: blocks.every(b => !b.querySelector('.katex-error')),
                jsLinks: msg.querySelectorAll('a[href^="javascript:"]').length,
                anyAnchor: msg.querySelectorAll('a').length,
                emCount: msg.querySelectorAll('em').length,
                codes,
                hasCurrency: rawText.includes('$100') && rawText.includes('$5 to $10') && rawText.includes('$10-$20'),
                loadedFonts: [...new Set(loadedFonts)],
                katexColor,
                textColor: getComputedStyle(document.body).color,
            };
        })()""")
        self.assertGreaterEqual(desktop_metrics["katexCount"], 11, desktop_metrics)
        self.assertEqual(desktop_metrics["blockCount"], 3, desktop_metrics)
        self.assertEqual(desktop_metrics["displayCount"], 3, desktop_metrics)
        self.assertGreaterEqual(desktop_metrics["inlineCount"], 8, desktop_metrics)
        self.assertTrue(desktop_metrics["nonZeroBoxes"], desktop_metrics)
        self.assertTrue(desktop_metrics["hasDataTex"], desktop_metrics)
        self.assertTrue(desktop_metrics["validBlocksHaveNoError"], desktop_metrics)
        self.assertEqual(desktop_metrics["jsLinks"], 0, desktop_metrics)
        self.assertEqual(desktop_metrics["anyAnchor"], 0, desktop_metrics)
        self.assertEqual(desktop_metrics["emCount"], 0, desktop_metrics)
        self.assertIn("$HOME", desktop_metrics["codes"])
        self.assertIn("$$raw$$", desktop_metrics["codes"])
        self.assertIn("sample", desktop_metrics["codes"])
        self.assertTrue(desktop_metrics["hasCurrency"], desktop_metrics)
        self.assertEqual(desktop_metrics["katexColor"], desktop_metrics["textColor"], desktop_metrics)
        self.assertTrue(any("KaTeX" in f for f in desktop_metrics["loadedFonts"]), desktop_metrics["loadedFonts"])
        await self.assert_swipe_layout(1440, 900)
        await save_shot("math-desktop-light")

        # Verify top-level .md-math-block is wrapped in .md-block with hover actions and copies/quotes clean non-duplicated TeX.
        math_block_check = await self.cdp.eval_js("""(() => {
            const msg = document.querySelector('[data-msg-id=msg_math_asst]');
            const topMathBlocks = [...msg.querySelectorAll(':scope > .msg-bubble > .md-block > .md-math-block')];
            return {
                wrappedCount: topMathBlocks.length,
                allHaveHoverBar: topMathBlocks.every(b => Boolean(b.parentElement.querySelector(':scope > .block-hover-bar'))),
                firstBlockIdx: topMathBlocks[0]?.parentElement.dataset.blockIdx ?? null,
                firstTex: topMathBlocks[0]?.dataset.tex ?? '',
            };
        })()""")
        self.assertEqual(math_block_check["wrappedCount"], 2, math_block_check)
        self.assertTrue(math_block_check["allHaveHoverBar"], math_block_check)
        self.assertIn(r"\text{score}_{k,n}", math_block_check["firstTex"], math_block_check)

        await self.cdp.eval_js("""(() => {
            window.__mathCopied = null;
            Object.defineProperty(navigator, 'clipboard', {
                configurable: true,
                value: { writeText: async (txt) => { window.__mathCopied = txt; } },
            });
        })()""")
        first_math_sel = f"[data-msg-id=msg_math_asst] .md-block[data-block-idx='{math_block_check['firstBlockIdx']}']"
        mx, my = await self.point_inside(f"{first_math_sel} > .md-math-block")
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": mx, "y": my})
        await self.wait(f"Number(getComputedStyle(q({json.dumps(first_math_sel + ' > .block-hover-bar')})).opacity) > 0.9")
        await self.click(f"{first_math_sel} .block-copy-btn")
        await self.wait("window.__mathCopied")
        copied_math = await self.cdp.eval_js("window.__mathCopied")
        self.assertEqual(copied_math, r"$$\text{score}_{k,n} = \omega_k \cdot \langle x_k,\ x_t(n) \rangle$$", copied_math)

        # Quote display math block -> clean $$...$$ in composer reply bar, zero MathML/HTML duplication.
        await self.click(f"{first_math_sel} .block-reply-btn")
        await self.wait("!q('#coordinator-pane .composer-reply-bar').classList.contains('hidden')")
        quoted_display = await self.cdp.eval_js("document.querySelector('#coordinator-pane .composer-reply-bar .composer-reply-excerpt')?.textContent || ''")
        self.assertEqual(quoted_display, r"$$\text{score}_{k,n} = \omega_k \cdot \langle x_k,\ x_t(n) \rangle$$", quoted_display)

        # Quote list/inline-math block -> clean $k$ and $x_k$ with zero KaTeX duplication, then cancel.
        await self.cdp.eval_js("document.querySelector('[data-msg-id=msg_math_asst] .md-block[data-block-idx=\"1\"] .block-reply-btn').click()")
        await self.wait("q('#coordinator-pane .composer-reply-bar .composer-reply-excerpt')?.textContent.includes('$x_k$')")
        quoted_inline = await self.cdp.eval_js("document.querySelector('#coordinator-pane .composer-reply-bar .composer-reply-excerpt')?.textContent || ''")
        self.assertIn("$k$", quoted_inline)
        self.assertIn("$x_k$", quoted_inline)
        self.assertIn("$x_t(n)$", quoted_inline)
        self.assertNotIn("x_kx_k", quoted_inline)
        self.assertNotIn("kk", quoted_inline)
        await self.click("#coordinator-pane .composer-reply-cancel")
        await self.wait("q('#coordinator-pane .composer-reply-bar').classList.contains('hidden')")

        # Verify Composer Markdown Preview renders inline + display KaTeX cleanly
        await self.fill("#composer-input", "Preview $x_k$:\n\n$$E = mc^2$$")
        await self.click("#btn-composer-md")
        await self.click("#btn-composer-preview")
        await self.wait("q('#composer-preview .md-math-block .katex-display') && q('#composer-preview .md-math-inline .katex')")
        preview_ok = await self.cdp.eval_js("""(() => {
            const p = document.getElementById('composer-preview');
            return {
                blocks: p.querySelectorAll('.md-math-block .katex-display').length,
                inlines: p.querySelectorAll('.md-math-inline .katex').length,
                errors: p.querySelectorAll('.katex-error').length,
            };
        })()""")
        self.assertEqual(preview_ok, {"blocks": 1, "inlines": 1, "errors": 0}, preview_ok)
        await self.click("#btn-composer-preview")
        await self.click("#btn-composer-md")
        await self.fill("#composer-input", "")

        # Verify Workspace Markdown File Preview renders KaTeX math cleanly too
        await self.click('[data-msg-id=msg_math_asst] .local-file-ref')
        await self.wait("q('#fp-body .preview-md-wrap .md-math-block .katex-display') && q('#fp-body .preview-md-wrap .md-math-inline .katex')")
        file_preview_ok = await self.cdp.eval_js("""(() => {
            const p = document.querySelector('#fp-body .preview-md-wrap');
            return {
                blocks: p.querySelectorAll('.md-math-block .katex-display').length,
                inlines: p.querySelectorAll('.md-math-inline .katex').length,
                errors: p.querySelectorAll('.katex-error').length,
            };
        })()""")
        self.assertEqual(file_preview_ok, {"blocks": 1, "inlines": 1, "errors": 0}, file_preview_ok)
        await self.click('#modal-file-preview .modal-close')
        await self.wait("q('#modal-file-preview').classList.contains('hidden')")

        # Switch to dark theme on desktop and verify contrast + capture dark screenshot
        await set_theme("dark")
        dark_colors = await self.cdp.eval_js("""(() => ({
            theme: document.documentElement.dataset.theme,
            katexColor: getComputedStyle(document.querySelector('[data-msg-id=msg_math_asst] .katex')).color,
            textColor: getComputedStyle(document.body).color,
        }))()""")
        self.assertEqual(dark_colors["theme"], "dark", dark_colors)
        self.assertEqual(dark_colors["katexColor"], dark_colors["textColor"], dark_colors)
        self.assertNotEqual(dark_colors["katexColor"], desktop_metrics["katexColor"])
        await self.assert_swipe_layout(1440, 900)
        await save_shot("math-desktop-dark")

        # 2. Mobile 390x844: zero page horizontal overflow, long display block scrolls internally
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.wait("innerWidth === 390")
        await self.cdp.eval_js("document.querySelector('[data-msg-id=msg_math_asst] .md-math-block')?.scrollIntoView({block:'center'})")
        mobile_dark = await self.cdp.eval_js("""(() => {
            const msg = document.querySelector('[data-msg-id=msg_math_asst]');
            const blocks = [...msg.querySelectorAll('.md-math-block')];
            const longBlock = blocks[blocks.length - 1];
            return {
                docOverflow: document.documentElement.scrollWidth - innerWidth,
                appOverflow: document.getElementById('app').scrollWidth - innerWidth,
                msgOverflow: document.getElementById('messages-container').scrollWidth - document.getElementById('messages-container').clientWidth,
                longScrollable: longBlock.scrollWidth > longBlock.clientWidth,
                longOverflowX: getComputedStyle(longBlock).overflowX,
            };
        })()""")
        self.assertLessEqual(mobile_dark["docOverflow"], 0, mobile_dark)
        self.assertLessEqual(mobile_dark["appOverflow"], 0, mobile_dark)
        self.assertLessEqual(mobile_dark["msgOverflow"], 0, mobile_dark)
        self.assertTrue(mobile_dark["longScrollable"], mobile_dark)
        self.assertEqual(mobile_dark["longOverflowX"], "auto", mobile_dark)
        await self.assert_swipe_layout(390, 844)
        await save_shot("math-mobile-dark")

        await set_theme("light")
        await self.assert_swipe_layout(390, 844)
        await save_shot("math-mobile-light")

        # 3. Verify zero external network requests and local serving of KaTeX assets + woff2 fonts
        urls = [url for _, url in self.cdp.network_requests]
        external = [u for u in urls if not u.startswith((self.browser_base, "data:", "blob:", "about:"))]
        self.assertEqual(external, [], f"External requests detected: {external}")
        self.assertTrue(any("/static/vendor/katex/katex.min.css" in u for u in urls), urls)
        self.assertTrue(any("/static/vendor/katex/katex.min.js" in u for u in urls), urls)
        self.assertTrue(any("/static/math.js" in u for u in urls), urls)
        self.assertTrue(any("/static/vendor/katex/fonts/" in u and ".woff2" in u for u in urls), urls)

    async def test_codex_style_live_work_trace_autofold_and_reload(self):
        """Verify the live work trace, quiet settled folds, reload, and error display."""
        capture_dir = os.environ.get("TERRACE_CAPTURE_WORK_TRACE_DIR")
        if capture_dir:
            Path(capture_dir).mkdir(parents=True, exist_ok=True)

        async def set_theme(theme):
            await self.cdp.send("Emulation.setEmulatedMedia", {
                "features": [{"name": "prefers-color-scheme", "value": theme}],
            })
            await asyncio.sleep(0.08)

        async def save_shot(name):
            if not capture_dir:
                return
            shot = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
            (Path(capture_dir) / f"{name}.png").write_bytes(base64.b64decode(shot["data"]))

        tid = self.new_project("Live Work Trace")["coordinator"]["id"]
        trace_steps = [
            {
                "step_type": "thinking",
                "step_index": 0,
                "text": "Plan: inspect local Pi installation and upstream package version, then run verification commands.",
            },
            {
                "step_type": "agent_response",
                "step_index": 1,
                "text": "I'm checking whether this machine already has the Pi coding agent CLI installed and looking up the upstream package details.",
            },
            {
                "step_type": "tool",
                "step_index": 2,
                "state": "DONE",
                "tool_name": "run_command",
                "tool_info": {"parameters": {"CommandLine": "which pi && node -v"}},
                "output": "v22.23.1",
                "duration_seconds": 0.4,
            },
            {
                "step_type": "tool",
                "step_index": 3,
                "state": "DONE",
                "tool_name": "web_search",
                "tool_info": {"parameters": {"query": "pi coding agent npm package"}},
                "output": "@mariozechner/pi-coding-agent",
                "duration_seconds": 0.6,
            },
            {
                "step_type": "agent_response",
                "step_index": 4,
                "text": "Confirmed the npm package and Node 22 environment. Next I'll verify the installed CLI version and help output.",
            },
            {
                "step_type": "tool",
                "step_index": 5,
                "state": "DONE",
                "tool_name": "run_command",
                "tool_info": {"parameters": {"CommandLine": "pi --version"}},
                "output": "0.66.1",
                "duration_seconds": 0.3,
            },
            {
                "step_type": "tool",
                "step_index": 6,
                "state": "ACTIVE",
                "tool_name": "run_command",
                "tool_info": {"parameters": {"CommandLine": "pi --help | head -n 5"}},
            },
        ]
        finish_steps = [
            {
                "step_type": "tool",
                "step_index": 6,
                "state": "DONE",
                "tool_name": "run_command",
                "tool_info": {"parameters": {"CommandLine": "pi --help | head -n 5"}},
                "output": "Usage: pi [options]",
                "duration_seconds": 0.5,
            },
        ]
        final_answer = (
            "Installed and verified the **Pi coding agent** CLI (`@mariozechner/pi-coding-agent`) locally on Node 22.\n\n"
            "- Binary: `pi` (`0.66.1`)\n"
            "- Verified `pi --version` and `pi --help` cleanly."
        )
        await set_theme("light")
        await self.open(1440, 900, thread=tid)
        (self.root / "trace-steps.json").write_text(json.dumps(trace_steps))
        (self.root / "trace-finish-steps.json").write_text(json.dumps(finish_steps))
        (self.root / "hold-trace-completion").touch()
        self.set_reply(final_answer)
        await self.fill("#composer-input", "Install Pi coding agent CLI locally and verify it works")
        async with self.websocket() as ws:
            await self.click("#btn-send")
            # The heading shrinks to a tool label while the fixture streams.
            # Click only once the command is active and the target has stopped moving.
            await self.wait("q('.activity-fold.is-live:not([open]) > summary:not(.is-morphing) "
                            ".work-trace-label')?.textContent === 'Running command'")
            await self.click(".activity-fold.is-live > summary")
            await self.wait(
                "q('.msg-wrap.is-streaming') && "
                "q('.activity-fold.is-live[open]') && "
                "document.querySelectorAll('.work-trace-commentary').length === 2 && "
                "document.querySelectorAll('.work-tool-group').length === 2 && "
                "q('.activity-fold.is-live .work-trace-label')?.textContent.trim() === 'Running command' && "
                "[...q('.activity-fold.is-live .work-trace-body').children].at(-1)?.querySelector('.work-tool-label')?.textContent.trim() === 'Running commands'"
            )
            # Wait briefly so elapsed timer ticks cleanly for visual screenshots.
            await asyncio.sleep(1.1)
            live_state = await self.cdp.eval_js("""(() => {
                const fold = document.querySelector('.activity-fold.is-live');
                const body = fold.querySelector('.work-trace-body');
                const kids = [...body.children].map(el => ({
                    cls: el.className,
                    text: el.querySelector('.work-tool-label')?.textContent || el.textContent.trim(),
                }));
                return {
                    hasBlinkingCursor: Boolean(document.querySelector('.streaming-cursor')),
                    open: fold.open,
                    liveLabel: fold.querySelector('.work-trace-label')?.textContent.trim(),
                    hasShimmer: Boolean(fold.querySelector('.work-trace-label.work-trace-shimmer')),
                    elapsed: fold.querySelector('.work-trace-elapsed')?.textContent.trim(),
                    bubbleExists: Boolean(document.querySelector('.msg-wrap.is-streaming > .msg-bubble')),
                    kids,
                    overflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
                };
            })()""")
            self.assertFalse(live_state["hasBlinkingCursor"], live_state)
            self.assertTrue(live_state["open"], live_state)
            self.assertFalse(live_state["hasShimmer"], live_state)
            self.assertEqual(live_state["liveLabel"], "Running command", live_state)
            self.assertRegex(live_state["elapsed"], r"^(?:<1s|\d+s|\d+m(?: \d+s)?)$", live_state)
            self.assertFalse(live_state["bubbleExists"], live_state)
            self.assertEqual(len(live_state["kids"]), 5, live_state)
            self.assertIn("work-trace-thinking", live_state["kids"][0]["cls"])
            self.assertIn("work-trace-commentary", live_state["kids"][1]["cls"])
            self.assertEqual(live_state["kids"][2]["text"], "Ran a command, searched the web")
            self.assertIn("work-trace-commentary", live_state["kids"][3]["cls"])
            self.assertEqual(live_state["kids"][4]["text"], "Running commands")
            self.assertEqual(live_state["overflow"], 0, live_state)

            await save_shot("01-live-streaming-desktop-light")
            await set_theme("dark")
            await save_shot("02-live-streaming-desktop-dark")
            await self.cdp.set_viewport(390, 844, mobile=True)
            await set_theme("light")
            await self.wait("document.documentElement.scrollWidth <= document.documentElement.clientWidth")
            await save_shot("03-live-streaming-mobile-light")
            await self.cdp.set_viewport(1440, 900, mobile=False)
            await self.wait("innerWidth === 1440")

            # Release turn -> auto-folds cleanly to pure Option 1 "Worked for ..." + clean final answer ONLY.
            (self.root / "complete-trace").touch()
            done = await self.event(ws, "message.done", lambda d: d["thread_id"] == tid)

        msg_id = done["message"]["id"]
        self.assertEqual(done["message"]["content"], final_answer)
        self.assertGreater(done["message"]["worked_ms"], 0)
        self.assertGreaterEqual(len(done["message"]["work_trace"]), 6)
        await self.wait(
            f"!q('.msg-wrap.is-streaming') && "
            f"q('[data-msg-id=\"{msg_id}\"] .activity-fold') && "
            f"!q('[data-msg-id=\"{msg_id}\"] .activity-fold').open && "
            f"q('[data-msg-id=\"{msg_id}\"] > .msg-bubble')?.textContent.includes('Installed and verified')"
        )
        settled = await self.cdp.eval_js(f"""(() => {{
            const wrap = document.querySelector('[data-msg-id="{msg_id}"]');
            const fold = wrap.querySelector(':scope > .activity-fold');
            const bubble = wrap.querySelector(':scope > .msg-bubble');
            return {{
                hasBlinkingCursor: Boolean(document.querySelector('.streaming-cursor')),
                open: fold.open,
                summaryText: fold.querySelector('.work-trace-label')?.textContent.trim(),
                bubbleText: bubble.textContent.trim(),
                overflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
            }};
        }})()""")
        self.assertFalse(settled["hasBlinkingCursor"], settled)
        self.assertFalse(settled["open"], settled)
        self.assertRegex(settled["summaryText"], r"^Worked for (?:<1s|\d+s|\d+m(?: \d+s)?)$", settled)
        self.assertNotIn("tool", settled["summaryText"].lower(), settled)
        self.assertNotIn("checking whether this machine", settled["bubbleText"], settled)
        self.assertNotIn("Confirmed the npm package", settled["bubbleText"], settled)
        self.assertEqual(settled["overflow"], 0, settled)

        await set_theme("light")
        await save_shot("04-settled-collapsed-desktop-light")
        await set_theme("dark")
        await save_shot("05-settled-collapsed-desktop-dark")
        await self.cdp.set_viewport(390, 844, mobile=True)
        await set_theme("light")
        await self.wait("document.documentElement.scrollWidth <= document.documentElement.clientWidth")
        await save_shot("06-settled-collapsed-mobile-light")
        await self.cdp.set_viewport(1440, 900, mobile=False)
        await self.wait("innerWidth === 1440")

        # Expand settled trace -> verify exact interleaved timeline & drill down into tool group.
        await self.click(f'[data-msg-id="{msg_id}"] .activity-fold > summary')
        await self.wait(
            f"q('[data-msg-id=\"{msg_id}\"] .activity-fold').open && "
            f"document.querySelectorAll('[data-msg-id=\"{msg_id}\"] .work-tool-group').length === 2"
        )
        expanded = await self.cdp.eval_js(f"""(() => {{
            const body = document.querySelector('[data-msg-id="{msg_id}"] .work-trace-body');
            return [...body.children].map(el => ({{
                cls: el.className,
                text: el.querySelector('.work-tool-label')?.textContent || el.textContent.trim(),
            }}));
        }})()""")
        self.assertEqual(len(expanded), 5, expanded)
        self.assertEqual(expanded[2]["text"], "Ran a command, searched the web")
        self.assertEqual(expanded[4]["text"], "Ran commands")

        await set_theme("light")
        await save_shot("07-settled-expanded-desktop-light")
        await set_theme("dark")
        await save_shot("08-settled-expanded-desktop-dark")
        await self.cdp.set_viewport(390, 844, mobile=True)
        await set_theme("light")
        await self.wait("document.documentElement.scrollWidth <= document.documentElement.clientWidth")
        await save_shot("09-settled-expanded-mobile-light")
        await self.cdp.set_viewport(1440, 900, mobile=False)
        await self.wait("innerWidth === 1440")

        # Expand first grouped tool row -> shows 2 .tool-card items.
        await self.click(f'[data-msg-id="{msg_id}"] .work-tool-group:nth-of-type(1) > summary')
        await self.wait(f"document.querySelectorAll('[data-msg-id=\"{msg_id}\"] .work-tool-group[open] .tool-card').length === 2")

        # ZH toggle parity: pure minimalist duration + localized grouped labels.
        await self.toggle_language()
        await self.wait(f"q('[data-msg-id=\"{msg_id}\"] .work-trace-label')?.textContent.startsWith('用时 ')")
        zh_labels = await self.cdp.eval_js(f"""(() => {{
            const wrap = document.querySelector('[data-msg-id="{msg_id}"]');
            return {{
                summary: wrap.querySelector('.work-trace-label')?.textContent.trim(),
                groups: [...wrap.querySelectorAll('.work-tool-label')].map(el => el.textContent.trim()),
            }};
        }})()""")
        self.assertNotIn("工具", zh_labels["summary"], zh_labels)
        self.assertEqual(zh_labels["groups"], ["运行了命令、搜索了网页", "运行了命令"], zh_labels)
        await self.toggle_language()
        await self.wait(f"q('[data-msg-id=\"{msg_id}\"] .work-trace-label')?.textContent.startsWith('Worked for ')")

        # Page reload persistence: stays cleanly folded with persisted worked_ms & expandable work_trace.
        prev_cache_saved = await self.cdp.eval_js(
            f"JSON.parse(localStorage.getItem('terrace_cache_{tid}') || 'null')?.savedAt || 0"
        )
        await self.cdp.reload()
        await self.wait(
            f"q('#conn-dot.ok') && q('[data-msg-id=\"{msg_id}\"] .activity-fold') && "
            f"!q('[data-msg-id=\"{msg_id}\"] .activity-fold').open && "
            f"(JSON.parse(localStorage.getItem('terrace_cache_{tid}') || 'null')?.savedAt || 0) > {prev_cache_saved}"
        )
        reloaded_label = await self.cdp.eval_js(
            f"document.querySelector('[data-msg-id=\"{msg_id}\"] .work-trace-label')?.textContent.trim()"
        )
        self.assertEqual(reloaded_label, settled["summaryText"])
        await self.click(f'[data-msg-id="{msg_id}"] .activity-fold > summary')
        await self.wait(
            f"q('[data-msg-id=\"{msg_id}\"] .activity-fold').open && "
            f"document.querySelectorAll('[data-msg-id=\"{msg_id}\"] .work-tool-group').length === 2"
        )
        await self.click(f'[data-msg-id="{msg_id}"] .work-tool-group:nth-of-type(1) > summary')
        await self.wait(f"document.querySelectorAll('[data-msg-id=\"{msg_id}\"] .work-tool-group[open] .tool-card').length === 2")

        # Clean up trace fixture files and verify text-only turn has zero folded trace once finished.
        for name in ("trace-steps.json", "trace-finish-steps.json", "hold-trace-completion", "complete-trace"):
            (self.root / name).unlink(missing_ok=True)
        self.set_reply("Plain text answer without tools.", hold=True)
        await self.fill("#composer-input", "Say hello plainly")
        async with self.websocket() as ws:
            await self.click("#btn-send")
            await self.wait("q('.msg-wrap.is-streaming > .work-live-status') && !q('.streaming-cursor')")
            (self.root / "release").touch()
            plain_done = await self.event(ws, "message.done", lambda d: d["thread_id"] == tid)
        plain_id = plain_done["message"]["id"]
        await self.wait(f"!q('.msg-wrap.is-streaming') && q('[data-msg-id=\"{plain_id}\"] > .msg-bubble')?.textContent === 'Plain text answer without tools.'")
        self.assertEqual(await self.cdp.eval_js(f"""(() => {{
            const wrap = document.querySelector('[data-msg-id="{plain_id}"]');
            return {{
                foldCount: wrap.querySelectorAll('.activity-fold').length,
                liveCount: wrap.querySelectorAll('.work-live-status').length,
            }};
        }})()"""), {"foldCount": 0, "liveCount": 0})

        # Reload stored interrupted turns and a genuine error.
        now_iso = datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")
        sample_trace = json.dumps([{"id": "c1", "kind": "commentary", "text": "Partial step."}])
        with closing(sqlite3.connect(self.data / "projects.db")) as database, database:
            database.execute(
                "INSERT INTO messages(id, thread_id, role, content, status, work_trace_json, worked_ms, created_at) "
                "VALUES (?, ?, 'assistant', ?, 'interrupted', ?, 42000, ?)",
                ("msg_trace_stopped", tid, "Partial answer.\n\n*[Turn stopped by user]*", sample_trace, now_iso),
            )
            database.execute(
                "INSERT INTO messages(id, thread_id, role, content, status, work_trace_json, worked_ms, created_at) "
                "VALUES (?, ?, 'assistant', ?, 'error', ?, 18000, ?)",
                ("msg_trace_failed", tid, "Command failed.", sample_trace, now_iso),
            )
        await self.cdp.reload()
        await self.wait(
            "q('#conn-dot.ok') && "
            "q('[data-msg-id=msg_trace_stopped] > .msg-bubble')?.textContent === 'Partial answer.' && "
            "q('[data-msg-id=msg_trace_stopped] > .msg-meta.is-quiet') && !q('[data-msg-id=msg_trace_stopped].has-visible-meta') && "
            "q('[data-msg-id=msg_trace_stopped] .activity-fold:not(.is-stopped) .work-trace-label')?.textContent.trim() === 'Worked for 42s' && "
            "!q('.msg-interrupted') && "
            "q('[data-msg-id=msg_trace_failed] .system-alert-detail')?.textContent === 'Command failed.' && "
            "q('[data-msg-id=msg_trace_failed] .activity-fold.is-failed .work-trace-label')?.textContent.trim() === 'Failed after 18s'"
        )

    async def test_interrupted_live_rows_disappear_or_settle_quietly(self):
        tid = self.new_project("Quiet stopped turns")["coordinator"]["id"]
        await self.open(thread=tid)
        for partial in ("", "A partial reply."):
            with self.subTest(partial=partial):
                self.set_reply(partial, hold=True, stream=True)
                await self.fill("#composer-input", "Stop this turn")
                async with self.websocket() as ws:
                    await self.click("#btn-send")
                    created = await self.event(ws, "message.created", lambda d: (
                        d["thread_id"] == tid and d["message"]["role"] == "assistant"
                    ))
                    msg_id = created["message"]["id"]
                    row = f'[data-msg-id="{msg_id}"]'
                    await self.wait(f"q({json.dumps(row + '.is-streaming > .work-live-status')})")
                    if partial:
                        await self.wait(f"q({json.dumps(row + ' > .msg-bubble')})?.textContent === {json.dumps(partial)}")
                    await self.click("#btn-stop")
                    interrupted = await self.event(ws, "message.done", lambda d: d["message"]["id"] == msg_id)
                    self.assertEqual(interrupted["message"]["status"], "interrupted")
                if partial:
                    await self.wait(
                        f"q({json.dumps(row + ':not(.is-streaming):not(.has-visible-meta) > .msg-meta.is-quiet')}) && "
                        f"q({json.dumps(row + ' > .msg-bubble')})?.textContent === {json.dumps(partial)} && "
                        "!q('.msg-interrupted')"
                    )
                else:
                    await self.wait(f"!q({json.dumps(row)}) && !q('.unread-divider')")

    async def test_interrupted_rows_with_approval_or_dispatch_remain_visible(self):
        project = self.new_project("Interrupted rows with cards")
        pid = project["project"]["id"]
        tid = project["coordinator"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Inspect the guide", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        dispatch_calls = json.dumps([{
            "name": "message_worker_thread", "status": "done", "parameters": {"thread_id": worker},
        }])
        now_iso = datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")
        with closing(sqlite3.connect(self.data / "projects.db")) as database, database:
            database.executemany(
                "INSERT INTO messages(id, thread_id, role, content, status, tool_calls_json, worked_ms, created_at) "
                "VALUES (?, ?, 'assistant', '', 'interrupted', ?, 42000, ?)",
                [("msg_quiet_approval", tid, "[]", now_iso), ("msg_quiet_dispatch", tid, dispatch_calls, now_iso)],
            )
            database.execute(
                "INSERT INTO thread_requests(id, project_id, thread_id, kind, owner, question, source_message_id, "
                "status, created_at, updated_at) VALUES ('req_quiet', ?, ?, 'authorization', 'user', ?, "
                "'msg_quiet_approval', 'completed', ?, ?)",
                (pid, tid, "Send the report?", now_iso, now_iso),
            )
            database.execute(
                "INSERT INTO approvals(request_id, category, action, target, scope, risk, decision, decision_source) "
                "VALUES ('req_quiet', 'external_message', 'Send the report', 'Test recipient', 'once', 'low', 'denied', 'user')"
            )

        await self.open(thread=tid)
        await self.wait(
            "q('[data-msg-id=msg_quiet_approval] .approval-card[data-approval-id=req_quiet]') && "
            f"""q('[data-msg-id=msg_quiet_dispatch] .coord-dispatch-row[data-jump-thread="{worker}"]') && """
            "q('[data-msg-id=msg_quiet_dispatch] .activity-fold:not(.is-stopped) .work-trace-label')?.textContent === 'Worked for 42s' && "
            "q('[data-msg-id=msg_quiet_approval]:not(.has-visible-meta) > .msg-meta.is-quiet') && "
            "q('[data-msg-id=msg_quiet_dispatch]:not(.has-visible-meta) > .msg-meta.is-quiet') && "
            "!q('.msg-interrupted')"
        )

    async def test_zombie_ws_shows_sent_and_steered_messages_immediately_and_recovers(self):
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": """
            window.__terraceWsTiming = {
                pingIntervalMs: 350,
                pongTimeoutMs: 550,
                postSendSyncMs: 300,
                retryBaseMs: 120,
                retryMaxMs: 400,
            };
            const NativeWebSocket = window.WebSocket;
            window.wsSockets = [];
            window.wsFreezeFirst = false;
            window.wsFreezeNew = false;
            window.wsPongCount = 0;
            window.wsFirstClosedByClient = false;
            window.WebSocket = class extends NativeWebSocket {
                constructor(...args) {
                    super(...args);
                    const index = window.wsSockets.length;
                    this._wsIndex = index;
                    this._frozen = index > 0 && window.wsFreezeNew;
                    window.wsSockets.push(this);
                }
                _isFrozen() {
                    return this._wsIndex === 0 ? window.wsFreezeFirst : (this._frozen && window.wsFreezeNew);
                }
                set onmessage(handler) {
                    super.onmessage = (event) => {
                        if (this._isFrozen()) return;
                        try {
                            const parsed = JSON.parse(event.data);
                            if (parsed.type === "pong" || parsed.type === "ws.pong") window.wsPongCount++;
                        } catch {}
                        if (handler) handler.call(this, event);
                    };
                }
                get onmessage() {
                    return super.onmessage;
                }
                send(data) {
                    if (this._isFrozen()) return;
                    return super.send(data);
                }
                close(...args) {
                    if (this._wsIndex === 0) window.wsFirstClosedByClient = true;
                    return super.close(...args);
                }
            };
        """})

        tid = self.new_project("Zombie WS Send Recovery")["coordinator"]["id"]
        await self.open(thread=tid)
        await self.wait("window.wsSockets.length >= 1 && q('#conn-dot.ok')")

        # Start an initial turn ("一起发布") and wait for its live Working row in Chrome.
        self.set_reply("第一轮已完成回复。", hold=True)
        await self.fill("#composer-input", "一起发布")
        async with self.websocket() as ws:
            await self.click("#btn-send")
            first_asst = await self.event(ws, "message.created", lambda d: (
                d["thread_id"] == tid and d["message"]["role"] == "assistant"
            ))
            first_asst_id = first_asst["message"]["id"]
            await self.wait(f"q('[data-msg-id=\"{first_asst_id}\"].is-streaming')")

            # Freeze the browser's WebSocket into a silent zombie (still OPEN, drops all
            # incoming frames and outgoing pings), and keep reconnects frozen during Phase 1 & 2.
            await self.cdp.eval_js("window.wsFreezeFirst = true; window.wsFreezeNew = true;")

            # Finish the first turn on the server while the browser's WS drops message.done & thread.updated.
            (self.root / "release").touch()
            await self.event(ws, "message.done", lambda d: d["message"]["id"] == first_asst_id)
            await self.event(ws, "thread.updated", lambda d: (
                d["thread"]["id"] == tid and d["thread"]["status"] != "running"
            ))

            # Confirm the browser STILL thinks the old turn is frozen in Working.
            self.assertTrue(await self.cdp.eval_js(f"!!document.querySelector('[data-msg-id=\"{first_asst_id}\"].is-streaming')"))

            # Phase 1: Send "draft" while WS is completely zombie and browser has stale Working state.
            self.set_reply("草稿准备中。", hold=True)
            await self.fill("#composer-input", "draft")
            await self.click("#btn-send")

            # User message "draft" must appear immediately, composer must clear, AND stale
            # Working turn must immediately reconcile to its finished reply via contradiction resync!
            await self.wait(f"""(() => {{
                const users = Array.from(document.querySelectorAll('.msg-wrap.role-user .msg-bubble'))
                    .map((el) => el.textContent.trim());
                const firstRow = document.querySelector('[data-msg-id="{first_asst_id}"]');
                return val('#composer-input') === '' &&
                    users.filter((t) => t === 'draft').length === 1 &&
                    firstRow && !firstRow.classList.contains('is-streaming') &&
                    firstRow.querySelector('.msg-bubble')?.textContent.includes('第一轮已完成回复。');
            }})()""")

            # Wait until the new "draft" turn is running on the server and visible as streaming.
            draft_asst = await self.event(ws, "message.created", lambda d: (
                d["thread_id"] == tid and d["message"]["role"] == "assistant" and d["message"]["id"] != first_asst_id
            ))
            await self.wait(f"q('[data-msg-id=\"{draft_asst['message']['id']}\"].is-streaming')")

            # Phase 2: Send a steer message ("发布检查清单进展如何？") while "draft" is running and WS is STILL zombie.
            self.set_reply("发布检查清单状态已同步。", hold=True)
            await self.fill("#composer-input", "发布检查清单进展如何？")
            await self.click("#btn-send")

            # Steered user message must appear immediately in the transcript (never vanish!).
            await self.wait("""(() => {
                const users = Array.from(document.querySelectorAll('.msg-wrap.role-user .msg-bubble'))
                    .map((el) => el.textContent.trim());
                return val('#composer-input') === '' &&
                    users.filter((t) => t === '发布检查清单进展如何？').length === 1;
            })()""")

            # Wait for the steered assistant turn to start on the server.
            steered_asst = await self.event(ws, "message.created", lambda d: (
                d["thread_id"] == tid and d["message"]["role"] == "assistant" and
                d["message"]["id"] not in (first_asst_id, draft_asst["message"]["id"])
            ))
            steered_asst_id = steered_asst["message"]["id"]

            # Phase 3: Confirm pong watchdog killed zombie socket #0 and spawned a reconnect,
            # then allow new sockets through (keeping socket #0 frozen) and verify full live recovery!
            await self.wait("window.wsFirstClosedByClient && window.wsSockets.length >= 2")
            await self.cdp.eval_js("window.wsFreezeNew = false;")
            await self.wait("q('#conn-dot.ok') && window.wsPongCount >= 1")

            # Release the steered reply and verify it arrives LIVE over the recovered WebSocket!
            (self.root / "release").touch()
            await self.event(ws, "message.done", lambda d: d["message"]["id"] == steered_asst_id)

        await self.wait(f"""(() => {{
            const row = document.querySelector('[data-msg-id="{steered_asst_id}"]');
            return row && !row.classList.contains('is-streaming') &&
                row.querySelector('.msg-bubble')?.textContent.includes('发布检查清单状态已同步。') &&
                !document.querySelector('.msg-wrap.is-streaming');
        }})()""")

        user_texts = await self.cdp.eval_js("""
            Array.from(document.querySelectorAll('.msg-wrap.role-user .msg-bubble'))
                .map((el) => el.textContent.trim())
        """)
        self.assertEqual(user_texts.count("一起发布"), 1, user_texts)
        self.assertEqual(user_texts.count("draft"), 1, user_texts)
        self.assertEqual(user_texts.count("发布检查清单进展如何？"), 1, user_texts)

    async def test_desktop_incremental_append_smooth_scroll_on_resume_and_live_updates(self):
        await self.verify_incremental_append_smooth_scroll_on_resume_and_live_updates(1440, 900)

    async def test_mobile_incremental_append_smooth_scroll_on_resume_and_live_updates(self):
        await self.verify_incremental_append_smooth_scroll_on_resume_and_live_updates(390, 844, mobile=True)

    async def verify_incremental_append_smooth_scroll_on_resume_and_live_updates(self, width, height, *, mobile=False):
        # Deliberately set huge ping/pong intervals so visibilitychange recovery MUST work
        # immediately without waiting for the 25s heartbeat timer.
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": """
            window.__terraceWsTiming = {
                pingIntervalMs: 30000,
                pongTimeoutMs: 25000,
                visibilitySyncMinIntervalMs: 50,
            };
            const NativeWebSocket = window.WebSocket;
            window.__wsFreeze = false;
            window.WebSocket = class extends NativeWebSocket {
                set onmessage(handler) {
                    super.onmessage = (event) => {
                        if (window.__wsFreeze) return;
                        if (handler) handler.call(this, event);
                    };
                }
                get onmessage() { return super.onmessage; }
                send(data) {
                    if (window.__wsFreeze) return;
                    return super.send(data);
                }
            };
        """})

        tid = await self.open_long_read_conversation(width, height, mobile=mobile)
        await self.wait("""(() => {
            const box = q('#messages-container');
            return box && box.scrollHeight - box.clientHeight - box.scrollTop <= 1;
        })()""")

        # 1. Live WS message.created + streaming -> done preserves earlier DOM nodes (object identity ===).
        before_live = await self.cdp.eval_js("""(() => {
            const rows = [...document.querySelectorAll('#coordinator-pane #message-list > .msg-wrap')];
            for (const row of rows) row.__persistedNode = true;
            return rows.map((row) => row.dataset.msgId);
        })()""")
        self.assertGreaterEqual(len(before_live), 2, before_live)

        self.set_reply("\n\n".join(f"Live streamed reply paragraph {i}." for i in range(10)), hold=True)
        async with self.websocket() as ws:
            self.api(f"/api/threads/{tid}/messages", "POST", {"content": "Live incoming turn from another client"})
            live_asst = await self.event(ws, "message.created", lambda d: (
                d["thread_id"] == tid and d["message"]["role"] == "assistant"
            ))
            live_asst_id = live_asst["message"]["id"]
            await self.wait(f"q('[data-msg-id=\"{live_asst_id}\"].is-streaming')")

            during_stream = await self.cdp.eval_js(f"""(() => {{
                const ids = {json.dumps(before_live)};
                return ids.every((id) => document.querySelector(`[data-msg-id="${{id}}"]`)?.__persistedNode === true);
            }})()""")
            self.assertTrue(during_stream, "earlier message DOM nodes must stay untouched when live streaming row arrives")

            (self.root / "release").touch()
            await self.event(ws, "message.done", lambda d: d["message"]["id"] == live_asst_id)

        await self.wait(f"""(() => {{
            const row = q('[data-msg-id="{live_asst_id}"]');
            const box = q('#messages-container');
            return row && !row.classList.contains('is-streaming') &&
                row.textContent.includes('Live streamed reply paragraph 9.') &&
                box.scrollHeight - box.clientHeight - box.scrollTop <= 1;
        }})()""")
        after_settle = await self.cdp.eval_js(f"""(() => {{
            const ids = {json.dumps(before_live)};
            return ids.every((id) => document.querySelector(`[data-msg-id="${{id}}"]`)?.__persistedNode === true);
        }})()""")
        self.assertTrue(after_settle, "earlier message DOM nodes must stay untouched when trailing streaming message settles")

        # 2. Tab resume (visibilitychange -> visible) with frozen WS:
        #    Must promptly fetch, append ONLY new nodes (zero DOM wipe), smooth-scroll down,
        #    keep stickToBottom === true, and NEVER flash Jump-to-Bottom button!
        before_away = await self.cdp.eval_js("""(() => {
            const box = document.querySelector('#messages-container');
            const btn = document.querySelector('#btn-scroll-bottom');
            const rows = [...document.querySelectorAll('#coordinator-pane #message-list > .msg-wrap')];
            for (const row of rows) row.__persistedNode = true;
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
            window.__wsFreeze = true;
            return rows.map((row) => row.dataset.msgId);
        })()""")

        main_target = (await self.cdp.send("Target.getTargetInfo"))["targetInfo"]["targetId"]

        async def hide_tab_and_run(work):
            other_page = await self.cdp.send("Target.createTarget", {"url": "about:blank"})
            closed = False
            try:
                await self.cdp.send("Target.activateTarget", {"targetId": other_page["targetId"]})
                await self.wait("document.hidden")
                await work()
                await self.cdp.send("Target.closeTarget", {"targetId": other_page["targetId"]})
                closed = True
                await self.cdp.send("Target.activateTarget", {"targetId": main_target})
                await self.cdp.send("Page.bringToFront")
            finally:
                if not closed:
                    await self.cdp.send("Target.closeTarget", {"targetId": other_page["targetId"]})

        # Insert 2 tall messages on the server while tab is hidden and WS is frozen.
        now = datetime.now(timezone.utc)
        body_one = "\n\n".join(f"Resume catch-up alpha paragraph {i}." for i in range(12))
        body_two = "\n\n".join(f"Resume catch-up beta paragraph {i}." for i in range(12))

        async def seed_resume_pair():
            with closing(sqlite3.connect(self.data / "projects.db")) as database, database:
                database.executemany(
                    "INSERT INTO messages(id, thread_id, role, content, status, created_at) VALUES (?, ?, ?, ?, 'done', ?)",
                    [
                        ("msg_resume_1", tid, "user", body_one, (now + timedelta(seconds=1)).isoformat().replace("+00:00", "Z")),
                        ("msg_resume_2", tid, "assistant", body_two, (now + timedelta(seconds=2)).isoformat().replace("+00:00", "Z")),
                    ],
                )

        # Return to the Terrace tab -> visibilitychange fires -> immediate incremental append + smooth scroll!
        await hide_tab_and_run(seed_resume_pair)
        await self.wait("!document.hidden")
        await self.wait("""(() => {
            const box = q('#messages-container');
            return q('[data-msg-id=msg_resume_1]') && q('[data-msg-id=msg_resume_2]') &&
                box.scrollHeight - box.clientHeight - box.scrollTop <= 1;
        })()""")

        resume_metrics = await self.cdp.eval_js(f"""(() => {{
            window.__jumpObserver?.disconnect();
            const ids = {json.dumps(before_away)};
            const box = document.querySelector('#messages-container');
            return {{
                allEarlierPersisted: ids.every((id) => document.querySelector(`[data-msg-id="${{id}}"]`)?.__persistedNode === true),
                smoothUsed: window.__smoothScrollCalls.some((c) => c && c.behavior === 'smooth'),
                jumpBtnFlashed: window.__jumpBtnFlashed,
                gap: box.scrollHeight - box.clientHeight - box.scrollTop,
                jumpBtnHidden: document.querySelector('#btn-scroll-bottom').classList.contains('hidden'),
            }};
        }})()""")
        self.assertEqual(resume_metrics["allEarlierPersisted"], True, resume_metrics)
        self.assertEqual(resume_metrics["smoothUsed"], True, resume_metrics)
        self.assertEqual(resume_metrics["jumpBtnFlashed"], False, resume_metrics)
        self.assertLessEqual(resume_metrics["gap"], 1, resume_metrics)
        self.assertEqual(resume_metrics["jumpBtnHidden"], True, resume_metrics)

        # 3. Scrolled-UP reading history MUST stay anchored (never hijacked) when new messages arrive on resume.
        # Refresh device metrics after tab hide/show so Chromium's compositor view bounds stay synced for CDP wheel input.
        await self.cdp.send("Emulation.clearDeviceMetricsOverride")
        await self.cdp.set_viewport(width, height, mobile=mobile)
        await self.scroll_chat_to(0)
        await self.visible("#btn-scroll-bottom")
        history_before = await self.cdp.eval_js("""(() => {
            const box = document.querySelector('#messages-container');
            const rows = [...document.querySelectorAll('#coordinator-pane #message-list > .msg-wrap')];
            for (const row of rows) row.__persistedNode = true;
            return {
                ids: rows.map((row) => row.dataset.msgId),
                scrollTop: box.scrollTop,
                firstTop: rows[0].getBoundingClientRect().top,
            };
        })()""")

        async def seed_history_safe_message():
            with closing(sqlite3.connect(self.data / "projects.db")) as database, database:
                database.execute(
                    "INSERT INTO messages(id, thread_id, role, content, status, created_at) VALUES (?, ?, 'assistant', ?, 'done', ?)",
                    (
                        "msg_resume_3",
                        tid,
                        "\n\n".join(f"History-safe catch-up paragraph {i}." for i in range(10)),
                        (now + timedelta(seconds=3)).isoformat().replace("+00:00", "Z"),
                    ),
                )
            await asyncio.sleep(0.08)

        await hide_tab_and_run(seed_history_safe_message)
        await self.wait("!document.hidden && q('[data-msg-id=msg_resume_3]')")

        history_after = await self.cdp.eval_js(f"""(() => {{
            const box = document.querySelector('#messages-container');
            const ids = {json.dumps(history_before["ids"])};
            const first = document.querySelector(`[data-msg-id="${{ids[0]}}"]`);
            return {{
                allEarlierPersisted: ids.every((id) => document.querySelector(`[data-msg-id="${{id}}"]`)?.__persistedNode === true),
                scrollTop: box.scrollTop,
                firstTop: first.getBoundingClientRect().top,
                jumpBtnVisible: document.querySelector('#btn-scroll-bottom').checkVisibility(),
            }};
        }})()""")
        self.assertTrue(history_after["allEarlierPersisted"], history_after)
        self.assertAlmostEqual(history_after["scrollTop"], history_before["scrollTop"], delta=2)
        self.assertAlmostEqual(history_after["firstTop"], history_before["firstTop"], delta=2)
        self.assertTrue(history_after["jumpBtnVisible"], history_after)
        await self.assert_swipe_layout(width, height)

    async def test_desktop_scroll_top_loads_earlier_messages_with_anchor_and_refresh_safety(self):
        await self.check_scroll_top_loads_earlier_messages(1440, 900, mobile=False)

    async def test_mobile_scroll_top_loads_earlier_messages_with_anchor_and_refresh_safety(self):
        await self.check_scroll_top_loads_earlier_messages(390, 844, mobile=True)

    async def check_scroll_top_loads_earlier_messages(self, width, height, *, mobile):
        project = self.new_project("Long history pagination")
        pid = project["project"]["id"]
        coord = project["coordinator"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Long worker history",
            "workspace_mode": "shared",
            "auto_start": False,
        })["thread"]["id"]

        start = datetime.now(timezone.utc) - timedelta(hours=2)
        coord_rows = [
            (
                f"m_{i:03d}",
                coord,
                "user" if i % 2 == 0 else "assistant",
                f"Coordinator history message {i:03d}.\n\nContext line for page verification item {i:03d}.",
                "done",
                (start + timedelta(seconds=i)).isoformat().replace("+00:00", "Z"),
            )
            for i in range(95)
        ]
        worker_rows = [
            (
                f"w_{i:03d}",
                worker,
                "user" if i % 2 == 0 else "assistant",
                f"Worker history message {i:03d}.\n\nDetail paragraph for worker item {i:03d}.",
                "done",
                (start + timedelta(seconds=i)).isoformat().replace("+00:00", "Z"),
            )
            for i in range(55)
        ]
        with closing(sqlite3.connect(self.data / "projects.db")) as database, database:
            database.executemany(
                "INSERT INTO messages(id, thread_id, role, content, status, created_at) VALUES (?, ?, ?, ?, ?, ?)",
                coord_rows + worker_rows,
            )

        await self.open(width, height, mobile=mobile, thread=coord)
        await self.wait("q('#coordinator-pane #message-list > [data-msg-id=m_094]')")

        # 1. Initial load renders latest 40 messages (m_055..m_094) with visible top history trigger.
        initial = await self.cdp.eval_js("""(() => {
            const box = document.querySelector('#messages-container');
            const rows = [...document.querySelectorAll('#coordinator-pane #message-list > .msg-wrap')];
            for (const row of rows) row.__persistedNode = true;
            const loader = document.querySelector('#messages-history-loader');
            const btn = document.querySelector('#btn-load-earlier');
            return {
                count: rows.length,
                firstId: rows[0]?.dataset.msgId,
                lastId: rows[rows.length - 1]?.dataset.msgId,
                loaderHidden: loader.classList.contains('hidden'),
                btnText: btn.textContent.trim(),
                btnHasSvg: Boolean(btn.querySelector('svg')),
                scrollTop: box.scrollTop,
                gap: box.scrollHeight - box.clientHeight - box.scrollTop,
            };
        })()""")
        self.assertEqual(initial["count"], 40, initial)
        self.assertEqual(initial["firstId"], "m_055", initial)
        self.assertEqual(initial["lastId"], "m_094", initial)
        self.assertFalse(initial["loaderHidden"], initial)
        self.assertEqual(initial["btnText"], "Load earlier messages", initial)
        self.assertTrue(initial["btnHasSvg"], initial)
        self.assertGreater(initial["scrollTop"], 200, initial)
        self.assertLessEqual(initial["gap"], 2, initial)
        await self.assert_swipe_layout(width, height)

        # Gate older-page fetches briefly so we can verify loading indicator, in-flight dedup,
        # and exact pre-prepend viewport anchor right before the real server response renders.
        await self.cdp.eval_js(f"""(() => {{
            const origFetch = window.fetch.bind(window);
            window.__olderFetchCalls = [];
            window.__olderGate = null;
            window.__armOlderGate = () => {{
                let release;
                const promise = new Promise((r) => {{ release = r; }});
                window.__olderGate = {{ promise, release, arrived: false }};
            }};
            window.fetch = async (input, init) => {{
                const rawUrl = input instanceof Request ? input.url : String(input);
                const parsed = new URL(rawUrl, location.href);
                if (parsed.pathname === {json.dumps(f"/api/threads/{coord}/messages")} &&
                    (!init?.method || init.method.toUpperCase() === 'GET') &&
                    parsed.searchParams.get('before')) {{
                    window.__olderFetchCalls.push(parsed.pathname + parsed.search);
                    const res = await origFetch(input, init);
                    if (window.__olderGate) {{
                        window.__olderGate.arrived = true;
                        await window.__olderGate.promise;
                    }}
                    return res;
                }}
                return origFetch(input, init);
            }};
        }})()""")

        # 2. Scroll to top -> auto-triggers page 2 (m_015..m_054), shows loading state, dedups,
        #    and preserves exact viewport position of m_055 (zero jump).
        await self.cdp.eval_js("window.__armOlderGate()")
        await self.wheel_chat(-20000, "#messages-container")
        await self.wait("window.__olderGate?.arrived === true")

        # Duplicate scroll events while in-flight must NOT fire a second request.
        await self.wheel_chat(-200, "#messages-container")
        before_page2 = await self.cdp.eval_js("""(() => {
            const box = document.querySelector('#messages-container');
            const btn = document.querySelector('#btn-load-earlier');
            const anchor = document.querySelector('#coordinator-pane [data-msg-id="m_055"]');
            return {
                fetchCount: window.__olderFetchCalls.length,
                fetchUrl: window.__olderFetchCalls[0],
                loadingClass: btn.classList.contains('is-loading'),
                ariaBusy: btn.getAttribute('aria-busy'),
                btnDisabled: btn.disabled,
                btnText: btn.textContent.trim(),
                scrollTop: box.scrollTop,
                anchorTop: anchor.getBoundingClientRect().top,
            };
        })()""")
        self.assertEqual(before_page2["fetchCount"], 1, before_page2)
        self.assertIn("before=m_055", before_page2["fetchUrl"], before_page2)
        self.assertTrue(before_page2["loadingClass"], before_page2)
        self.assertEqual(before_page2["ariaBusy"], "true", before_page2)
        self.assertTrue(before_page2["btnDisabled"], before_page2)
        self.assertEqual(before_page2["btnText"], "Loading earlier messages…", before_page2)

        await self.cdp.eval_js("window.__olderGate.release(); window.__olderGate = null;")
        await self.wait("q('#coordinator-pane #message-list > [data-msg-id=m_015]')")

        after_page2 = await self.cdp.eval_js("""(() => {
            const box = document.querySelector('#messages-container');
            const rows = [...document.querySelectorAll('#coordinator-pane #message-list > .msg-wrap')];
            const anchor = document.querySelector('#coordinator-pane [data-msg-id="m_055"]');
            const m15 = document.querySelector('#coordinator-pane [data-msg-id="m_015"]');
            if (m15) m15.__persistedNode = true;
            return {
                count: rows.length,
                firstId: rows[0]?.dataset.msgId,
                lastId: rows[rows.length - 1]?.dataset.msgId,
                anchorPersisted: anchor?.__persistedNode === true,
                anchorTop: anchor.getBoundingClientRect().top,
                scrollTop: box.scrollTop,
                loaderHidden: document.querySelector('#messages-history-loader').classList.contains('hidden'),
            };
        })()""")
        self.assertEqual(after_page2["count"], 80, after_page2)
        self.assertEqual(after_page2["firstId"], "m_015", after_page2)
        self.assertEqual(after_page2["lastId"], "m_094", after_page2)
        self.assertTrue(after_page2["anchorPersisted"], after_page2)
        self.assertAlmostEqual(after_page2["anchorTop"], before_page2["anchorTop"], delta=2, msg=str(after_page2))
        self.assertGreater(after_page2["scrollTop"], 400, after_page2)
        self.assertFalse(after_page2["loaderHidden"], after_page2)

        # 3. Continue scrolling up -> auto-triggers final page (m_000..m_014), preserves m_015 anchor,
        #    and cleanly hides the top loader once oldest message is reached.
        await self.cdp.eval_js("window.__armOlderGate()")
        await self.wheel_chat(-30000, "#messages-container")
        await self.wait("window.__olderGate?.arrived === true")

        before_page3 = await self.cdp.eval_js("""(() => {
            const anchor = document.querySelector('#coordinator-pane [data-msg-id="m_015"]');
            return {
                fetchCount: window.__olderFetchCalls.length,
                fetchUrl: window.__olderFetchCalls[1],
                anchorTop: anchor.getBoundingClientRect().top,
            };
        })()""")
        self.assertEqual(before_page3["fetchCount"], 2, before_page3)
        self.assertIn("before=m_015", before_page3["fetchUrl"], before_page3)

        await self.cdp.eval_js("window.__olderGate.release(); window.__olderGate = null;")
        await self.wait(
            "q('#coordinator-pane #message-list > [data-msg-id=m_000]') && "
            "q('#messages-history-loader').classList.contains('hidden')"
        )

        after_page3 = await self.cdp.eval_js("""(() => {
            const rows = [...document.querySelectorAll('#coordinator-pane #message-list > .msg-wrap')];
            const anchor = document.querySelector('#coordinator-pane [data-msg-id="m_015"]');
            const m0 = document.querySelector('#coordinator-pane [data-msg-id="m_000"]');
            if (m0) m0.__persistedNode = true;
            return {
                count: rows.length,
                firstId: rows[0]?.dataset.msgId,
                lastId: rows[rows.length - 1]?.dataset.msgId,
                anchorPersisted: anchor?.__persistedNode === true,
                anchorTop: anchor.getBoundingClientRect().top,
                loaderHidden: document.querySelector('#messages-history-loader').classList.contains('hidden'),
            };
        })()""")
        self.assertEqual(after_page3["count"], 95, after_page3)
        self.assertEqual(after_page3["firstId"], "m_000", after_page3)
        self.assertEqual(after_page3["lastId"], "m_094", after_page3)
        self.assertTrue(after_page3["anchorPersisted"], after_page3)
        self.assertAlmostEqual(after_page3["anchorTop"], before_page3["anchorTop"], delta=2, msg=str(after_page3))
        self.assertTrue(after_page3["loaderHidden"], after_page3)
        await self.assert_swipe_layout(width, height)

        # 4. Subsequent live WS arrival + tab-resume hydratePane refresh (which returns only latest 40)
        #    must NEVER wipe or truncate the already-loaded older messages!
        self.set_reply("Live reply after loading full history.")
        async with self.websocket() as ws:
            await self.fill("#composer-input", "Live prompt after loading full history")
            await self.click("#btn-send", touch=mobile)
            done = await self.event(ws, "message.done", lambda d: d["thread_id"] == coord)
        await self.wait(f"q('#coordinator-pane [data-msg-id=\"{done['message']['id']}\"]')?.textContent.includes('Live reply after loading full history.')")

        main_target = (await self.cdp.send("Target.getTargetInfo"))["targetInfo"]["targetId"]
        other_page = await self.cdp.send("Target.createTarget", {"url": "about:blank"})
        try:
            await self.cdp.send("Target.activateTarget", {"targetId": other_page["targetId"]})
            await self.wait("document.hidden")
            await asyncio.sleep(0.08)
        finally:
            await self.cdp.send("Target.closeTarget", {"targetId": other_page["targetId"]})
            await self.cdp.send("Target.activateTarget", {"targetId": main_target})
            await self.cdp.send("Page.bringToFront")
        await self.wait("!document.hidden")
        await asyncio.sleep(0.25)

        after_live_and_refresh = await self.cdp.eval_js(f"""(() => {{
            const rows = [...document.querySelectorAll('#coordinator-pane #message-list > .msg-wrap')];
            const m0 = document.querySelector('#coordinator-pane [data-msg-id="m_000"]');
            const m55 = document.querySelector('#coordinator-pane [data-msg-id="m_055"]');
            return {{
                count: rows.length,
                firstId: rows[0]?.dataset.msgId,
                lastId: rows[rows.length - 1]?.dataset.msgId,
                hasOldest: Boolean(m0),
                m0Persisted: m0?.__persistedNode === true,
                m55Persisted: m55?.__persistedNode === true,
                hasLiveReply: Boolean(document.querySelector('#coordinator-pane [data-msg-id="{done["message"]["id"]}"]')),
                loaderHidden: document.querySelector('#messages-history-loader').classList.contains('hidden'),
            }};
        }})()""")
        self.assertEqual(after_live_and_refresh["count"], 97, after_live_and_refresh)
        self.assertEqual(after_live_and_refresh["firstId"], "m_000", after_live_and_refresh)
        self.assertTrue(after_live_and_refresh["hasOldest"], after_live_and_refresh)
        self.assertTrue(after_live_and_refresh["m0Persisted"], after_live_and_refresh)
        self.assertTrue(after_live_and_refresh["m55Persisted"], after_live_and_refresh)
        self.assertTrue(after_live_and_refresh["hasLiveReply"], after_live_and_refresh)
        self.assertTrue(after_live_and_refresh["loaderHidden"], after_live_and_refresh)

        # 5. Reload (SWR boot cache + revalidation) restores latest 40 with visible top loader,
        #    and scrolling to top loads older messages cleanly again.
        await self.cdp.reload()
        await self.wait(
            f"q('#conn-dot.ok') && q('#coordinator-pane [data-msg-id=\"{done['message']['id']}\"]') && "
            "!q('#messages-history-loader').classList.contains('hidden') && "
            "q('#messages-container').scrollTop > 200"
        )
        await asyncio.sleep(0.15)
        await self.wheel_chat(-20000, "#messages-container")
        await self.wait("q('#coordinator-pane [data-msg-id=m_017]')")

        # 6. Worker pane (Desktop split pane OR Mobile single-pane Worker):
        #    Initial latest 40 (w_015..w_054), scroll to top loads w_000..w_014 with anchor preserved & hides loader.
        if mobile:
            await self.open_phone_sidebar()
        await self.click(f"[data-thread-id='{worker}']", touch=mobile)
        worker_box = "#messages-container" if mobile else "#worker-messages-container"
        worker_loader = "#messages-history-loader" if mobile else "#worker-messages-history-loader"
        worker_list = "#worker-pane .message-list"
        await self.wait(
            f"q('{worker_list} > [data-msg-id=w_054]') && !q('{worker_loader}').classList.contains('hidden')"
        )
        worker_before = await self.cdp.eval_js(f"""(() => {{
            const rows = [...document.querySelectorAll('{worker_list} > .msg-wrap')];
            for (const row of rows) row.__persistedNode = true;
            return {{ count: rows.length, firstId: rows[0]?.dataset.msgId }};
        }})()""")
        self.assertEqual(worker_before["count"], 40, worker_before)
        self.assertEqual(worker_before["firstId"], "w_015", worker_before)

        await self.wheel_chat(-20000, worker_box)
        await self.wait(
            f"q('{worker_list} > [data-msg-id=w_000]') && q('{worker_loader}').classList.contains('hidden')"
        )
        worker_after = await self.cdp.eval_js(f"""(() => {{
            const rows = [...document.querySelectorAll('{worker_list} > .msg-wrap')];
            const w15 = document.querySelector('{worker_list} > [data-msg-id="w_015"]');
            return {{
                count: rows.length,
                firstId: rows[0]?.dataset.msgId,
                lastId: rows[rows.length - 1]?.dataset.msgId,
                w15Persisted: w15?.__persistedNode === true,
                loaderHidden: document.querySelector('{worker_loader}').classList.contains('hidden'),
            }};
        }})()""")
        self.assertEqual(worker_after["count"], 55, worker_after)
        self.assertEqual(worker_after["firstId"], "w_000", worker_after)
        self.assertEqual(worker_after["lastId"], "w_054", worker_after)
        self.assertTrue(worker_after["w15Persisted"], worker_after)
        self.assertTrue(worker_after["loaderHidden"], worker_after)
        await self.assert_swipe_layout(width, height)

    async def test_live_status_capsule_orb_tool_morph_reply_handoff_and_reduced_motion(self):
        """Verify borderless live status, stars <-> tool icon morphing, elapsed-tick isolation, reply reveal, settled quietness, and reduced-motion."""
        cli = self.root / "missing-pi"
        cli.write_text(
            """#!/usr/bin/env python3
import json, sys, time
from pathlib import Path
if '--list-models' in sys.argv:
    print('fixture  model  16k  4k  no  no')
    sys.exit()
root = Path(__file__).parent
def emit(kind, **fields):
    print(json.dumps(dict(type=kind, **fields)), flush=True)
def wait_for(name):
    target = root / name
    deadline = time.monotonic() + 120
    while not target.exists():
        if time.monotonic() >= deadline:
            sys.exit(f'Timed out waiting for {name}')
        time.sleep(0.03)
    return target.read_text().strip()
input()
input()
emit('response', id='state', command='get_state', success=True, data=dict(sessionId='6844ec78-f427-4638-a339-f28e72455511'))
emit('response', id='prompt', command='prompt', success=True, data=dict(disposition='started'))
emit('message_start', message=dict(role='assistant'))
worker_id = wait_for('step-dispatch')
emit('tool_execution_start', toolCallId='tc_dispatch', toolName='spawn_worker_thread', args=dict(title='Audit release notes'))
wait_for('step-dispatch-done')
emit('tool_execution_end', toolCallId='tc_dispatch', toolName='spawn_worker_thread',
     result=dict(content=[dict(type='text', text=json.dumps(dict(thread_id=worker_id)))]))
wait_for('step-search')
emit('tool_execution_start', toolCallId='tc_search', toolName='grep_search', args=dict(query='changelog'))
wait_for('step-reply-1')
emit('tool_execution_end', toolCallId='tc_search', toolName='grep_search',
     result=dict(content=[dict(type='text', text='CHANGELOG.md:12')]))
emit('message_update', assistantMessageEvent=dict(type='text_delta', delta='Started the release audit and verified the changelog links.'))
wait_for('step-reply-2')
emit('message_update', assistantMessageEvent=dict(type='text_delta', delta='\\n\\nAll headings match the tagged build.'))
wait_for('step-cmd')
emit('tool_execution_start', toolCallId='tc_cmd', toolName='run_command', args=dict(CommandLine='git status -sb'))
wait_for('step-done')
emit('tool_execution_end', toolCallId='tc_cmd', toolName='run_command',
     result=dict(content=[dict(type='text', text='## main')]))
emit('message_end', message=dict(
    role='assistant',
    content=[dict(type='text', text='Started the release audit and verified the changelog links.\\n\\nAll headings match the tagged build.')],
    stopReason='stop',
))
emit('agent_settled', aborted=False)
sys.stdin.readline()
""",
            encoding="utf-8",
        )
        cli.chmod(0o700)
        workspace = self.scan / "release-notes"
        workspace.mkdir()
        project = self.api("/api/projects", "POST", {
            "name": "Release audit",
            "workspace_path": str(workspace),
            "coordinator_driver": "pi",
            "coordinator_model": "fixture/model",
        })
        pid = project["project"]["id"]
        cid = project["coordinator"]["id"]
        self.api(f"/api/projects/{pid}", "PATCH", {"theme_color": "amber"})
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Audit release notes",
            "workspace_mode": "shared",
            "auto_start": False,
        })["thread"]["id"]
        self.api(f"/api/threads/{worker}", "PATCH", {"status": "running"})

        await self.open(1440, 900, thread=cid)
        await self.choose_theme("light", via_js=True)
        await self.fill("#composer-input", "Audit the release notes and summarize status")

        async with self.websocket() as ws:
            await self.click("#btn-send")
            await self.wait(
                "q('.msg-wrap.is-streaming > .work-live-status[data-indicator-mode=\"orb\"]') && "
                "q('.work-live-status .work-trace-label')?.textContent === 'Thinking'"
            )
            # Install observers to confirm elapsed ticks do NOT re-trigger phase reveal or width morph.
            await self.cdp.eval_js("""(() => {
                window.__motionAudit = { phaseRevealCount: 0, widthStyleWrites: 0, bubbleRevealCount: 0 };
                const live = document.querySelector('.work-live-status');
                const slot = live.querySelector('.work-trace-label-slot');
                new MutationObserver((records) => {
                    for (const rec of records) {
                        if (rec.attributeName === 'class' && slot.classList.contains('is-phase-entering')) {
                            window.__motionAudit.phaseRevealCount++;
                        }
                    }
                }).observe(slot, { attributes: true, attributeFilter: ['class'] });
                new MutationObserver((records) => {
                    for (const rec of records) {
                        if (rec.attributeName === 'style' && live.style.width) {
                            window.__motionAudit.widthStyleWrites++;
                        }
                    }
                }).observe(live, { attributes: true, attributeFilter: ['style'] });
            })()""")

            first_elapsed = await self.cdp.eval_js("document.querySelector('.work-live-status .work-trace-elapsed').textContent")
            await self.wait(
                f"document.querySelector('.work-live-status .work-trace-elapsed')?.textContent !== {json.dumps(first_elapsed)}"
            )
            thinking_check = await self.cdp.eval_js("""(() => {
                const live = document.querySelector('.work-live-status');
                const cs = getComputedStyle(live);
                const stars = live.querySelector('.work-stars');
                const box = live.querySelector('.work-status-indicator').getBoundingClientRect();
                const center = new DOMPoint(12, 12).matrixTransform(stars.getScreenCTM());
                // At full pulse every point must fit inside the circle swept by the rotating stars.
                const fits = [...stars.querySelectorAll('path')].every(path => {
                    const length = path.getTotalLength();
                    const matrix = stars.getScreenCTM();
                    for (let i = 0; i <= 100; ++i) {
                        const p = path.getPointAtLength(length * i / 100).matrixTransform(matrix);
                        if (Math.hypot(p.x - center.x, p.y - center.y) > box.width / 2) return false;
                    }
                    return true;
                });
                return {
                    box: [box.width, box.height],
                    fits: fits && box.left >= live.getBoundingClientRect().left &&
                        Math.abs(center.x - box.left - box.width / 2) < 0.1 && Math.abs(center.y - box.top - box.height / 2) < 0.1,
                    filterDefsCount: document.querySelectorAll('#terrace-goo-orb').length,
                    mode: live.dataset.indicatorMode,
                    border: cs.borderWidth, shadow: cs.boxShadow, background: cs.backgroundColor,
                    height: Math.round(live.getBoundingClientRect().height),
                    stars: stars.querySelectorAll("path").length,
                    elapsedAriaHidden: live.querySelector('.work-trace-elapsed')?.getAttribute('aria-hidden'),
                    audit: window.__motionAudit,
                    overflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
                };
            })()""")
            self.assertEqual(thinking_check["filterDefsCount"], 1, thinking_check)
            self.assertEqual(thinking_check["mode"], "orb", thinking_check)
            self.assertEqual(thinking_check["border"], "0px")
            self.assertEqual(thinking_check["shadow"], "none")
            self.assertEqual(thinking_check["background"], "rgba(0, 0, 0, 0)")
            self.assertEqual(thinking_check["stars"], 3)
            self.assertEqual(thinking_check["box"], [22, 22])
            self.assertTrue(thinking_check["fits"], thinking_check)
            self.assertEqual(thinking_check["elapsedAriaHidden"], "true", thinking_check)
            self.assertEqual(thinking_check["audit"]["phaseRevealCount"], 0, thinking_check)
            self.assertEqual(thinking_check["audit"]["widthStyleWrites"], 0, thinking_check)
            self.assertEqual(thinking_check["overflow"], 0, thinking_check)

            # Transition 1: Thinking (orb) -> Coordinating workers (tool icon), across live-status -> activity-fold handoff.
            (self.root / "step-dispatch").write_text(worker)
            await self.wait(
                "q('.activity-fold.is-live > summary[data-indicator-mode=\"tool\"][data-tool-category=\"worker\"]') && "
                "q('.activity-fold.is-live .work-trace-label')?.textContent === 'Coordinating workers'"
            )
            await self.wait("!q('.activity-fold.is-live > summary').classList.contains('is-morphing')")
            dispatch_capsule = await self.cdp.eval_js("""(() => {
                const summary = document.querySelector('.activity-fold.is-live > summary');
                const box = summary.querySelector('.work-status-indicator').getBoundingClientRect();
                const icon = summary.querySelector('.work-status-tool-ico svg.work-tool-svg').getBoundingClientRect();
                return {
                    inlineWidth: summary.style.width,
                    toolFits: box.width === 22 && box.height === 22 && icon.width > 0 && icon.height > 0 &&
                        icon.width <= box.width && icon.height <= box.height &&
                        Math.abs(icon.left + icon.width / 2 - box.left - box.width / 2) < 0.1 &&
                        Math.abs(icon.top + icon.height / 2 - box.top - box.height / 2) < 0.1,
                    orbOpacity: Number(getComputedStyle(summary.querySelector('.work-status-orb')).opacity),
                    toolOpacity: Number(getComputedStyle(summary.querySelector('.work-status-tool-ico')).opacity),
                };
            })()""")
            self.assertEqual(dispatch_capsule["inlineWidth"], "", dispatch_capsule)
            self.assertTrue(dispatch_capsule["toolFits"], dispatch_capsule)

            # Complete dispatch tool -> inline running worker row appears + capsule returns to Working orb.
            (self.root / "step-dispatch-done").write_text("ok")
            await self.wait(
                f"q('.coord-dispatch-row.is-running[data-jump-thread=\"{worker}\"] .coord-dispatch-working-label')?.textContent === 'Working' && "
                "q('.activity-fold.is-live > summary[data-indicator-mode=\"orb\"]') && "
                "q('.activity-fold.is-live .work-trace-label')?.textContent === 'Working'"
            )
            row_check = await self.cdp.eval_js(f"""(() => {{
                const row = document.querySelector('.coord-dispatch-row.is-running[data-jump-thread="{worker}"]');
                const dot = row.querySelector('.status-dot.running');
                const orb = dot.querySelector('.work-orb-svg');
                const label = row.querySelector('.coord-dispatch-working-label');
                const animations = orb.getAnimations({{subtree: true}});
                const geometry = fraction => {{
                    for (const anim of animations) anim.currentTime = fraction * anim.effect.getTiming().duration;
                    return [row, orb, label].map(el => {{
                        const r = el.getBoundingClientRect();
                        return [r.x, r.y, r.width, r.height];
                    }});
                }};
                const centerY = el => el.getBoundingClientRect().y + el.getBoundingClientRect().height / 2;
                return {{
                    motions: animations.map(a => a.animationName).sort(),
                    stable: JSON.stringify(geometry(0)) === JSON.stringify(geometry(0.25)),
                    offset: Math.abs(centerY(orb) - centerY(label)),
                    shadow: getComputedStyle(dot).boxShadow,
                    filter: getComputedStyle(orb.querySelector('.work-orb-goo')).filter,
                    aria: row.querySelector('.coord-dispatch-state').getAttribute('aria-label'),
                    workingDisplay: getComputedStyle(row.querySelector('.coord-dispatch-working')).display,
                    workingText: label.textContent,
                }};
            }})()""")
            self.assertEqual(row_check["motions"], ["workOrbDotA", "workOrbDotB"], row_check)
            self.assertTrue(row_check["stable"], row_check)
            self.assertLessEqual(row_check["offset"], 0.5, row_check)
            self.assertEqual(row_check["shadow"], "none", row_check)
            self.assertEqual(row_check["filter"], "none", row_check)
            self.assertEqual(row_check["aria"], "Working", row_check)
            self.assertIn(row_check["workingDisplay"], ("flex", "inline-flex"), row_check)
            self.assertEqual(row_check["workingText"], "Working", row_check)

            # Transition 2: Working (orb) -> Searching (search icon).
            (self.root / "step-search").write_text("ok")
            await self.wait(
                "q('.activity-fold.is-live > summary[data-indicator-mode=\"tool\"][data-tool-category=\"search\"]') && "
                "q('.activity-fold.is-live .work-trace-label')?.textContent === 'Searching'"
            )
            await self.wait("!q('.activity-fold.is-live > summary').classList.contains('is-morphing')")

            # Check light & dark themes on desktop + mobile (zero horizontal overflow).
            for width, height, mobile in ((1440, 900, False), (390, 844, True)):
                await self.cdp.set_viewport(width, height, mobile=mobile)
                for theme in ("light", "dark"):
                    await self.choose_theme(theme, via_js=True)
                    await self.wait("document.documentElement.scrollWidth <= document.documentElement.clientWidth")
            await self.cdp.set_viewport(1440, 900, mobile=False)
            await self.choose_theme("light", via_js=True)

            # Observe reply bubble creation: first delta reveals once; second delta must NOT re-trigger reveal.
            await self.cdp.eval_js("""(() => {
                const wrap = document.querySelector('.msg-wrap.is-streaming');
                window.__bubbleReveals = 0;
                new MutationObserver((records) => {
                    for (const rec of records) {
                        if (rec.type === 'childList') {
                            for (const node of rec.addedNodes) {
                                if (node.classList?.contains('msg-bubble')) {
                                    if (node.classList.contains('msg-bubble-reveal')) window.__bubbleReveals++;
                                    new MutationObserver((inner) => {
                                        for (const r of inner) {
                                            if (r.attributeName === 'class' && node.classList.contains('msg-bubble-reveal')) {
                                                window.__bubbleReveals++;
                                            }
                                        }
                                    }).observe(node, { attributes: true, attributeFilter: ['class'] });
                                }
                            }
                        }
                    }
                }).observe(wrap, { childList: true });
            })()""")
            (self.root / "step-reply-1").write_text("ok")
            await self.wait(
                "q('.msg-wrap.is-streaming > .msg-bubble')?.textContent.includes('Started the release audit') && "
                "q('.activity-fold.is-live > summary[data-indicator-mode=\"orb\"]')"
            )
            await self.wait("!q('.msg-wrap.is-streaming > .msg-bubble').classList.contains('msg-bubble-reveal')")
            reveals_after_first = await self.cdp.eval_js("window.__bubbleReveals")
            self.assertGreaterEqual(reveals_after_first, 1)

            (self.root / "step-reply-2").write_text("ok")
            await self.wait("q('.msg-wrap.is-streaming > .msg-bubble')?.textContent.includes('tagged build')")
            reveals_after_second = await self.cdp.eval_js("window.__bubbleReveals")
            self.assertEqual(reveals_after_second, reveals_after_first)

            # Emulate prefers-reduced-motion: reduce -> stars and compact orb animations disabled, instant phase change.
            await self.cdp.send("Emulation.setEmulatedMedia", {
                "features": [{"name": "prefers-reduced-motion", "value": "reduce"}],
            })
            reduced_check = await self.cdp.eval_js("""(() => {
                const summary = document.querySelector('.activity-fold.is-live > summary');
                const stars = summary.querySelector('.work-stars');
                const workLbl = document.querySelector('.coord-dispatch-working-label');
                const dispatch = document.querySelector('.coord-dispatch-row .status-dot.running');
                return {
                    dispatchShadow: getComputedStyle(dispatch).boxShadow,
                    dispatchAnim: getComputedStyle(dispatch.querySelector('.work-orb-dot-a')).animationName,
                    dispatchSplit: getComputedStyle(dispatch.querySelector('.work-orb-dot-b')).display,
                    stars: stars.getAnimations({subtree:true}).length,
                    workAnim: getComputedStyle(workLbl).animationName,
                };
            })()""")
            self.assertEqual(reduced_check["stars"], 0)
            self.assertEqual(reduced_check["workAnim"], "none", reduced_check)
            self.assertEqual(reduced_check["dispatchShadow"], "none", reduced_check)
            self.assertEqual(reduced_check["dispatchAnim"], "none", reduced_check)
            self.assertEqual(reduced_check["dispatchSplit"], "none", reduced_check)

            (self.root / "step-cmd").write_text("ok")
            await self.wait(
                "q('.activity-fold.is-live > summary[data-indicator-mode=\"tool\"][data-tool-category=\"command\"]') && "
                "q('.activity-fold.is-live .work-trace-label')?.textContent === 'Running command'"
            )
            reduced_phase = await self.cdp.eval_js("""(() => {
                const summary = document.querySelector('.activity-fold.is-live > summary');
                return {
                    isMorphing: summary.classList.contains('is-morphing'),
                    inlineWidth: summary.style.width,
                    phaseEntering: summary.querySelector('.work-trace-label-slot').classList.contains('is-phase-entering'),
                };
            })()""")
            self.assertFalse(reduced_phase["isMorphing"], reduced_phase)
            self.assertEqual(reduced_phase["inlineWidth"], "", reduced_phase)
            self.assertFalse(reduced_phase["phaseEntering"], reduced_phase)

            await self.cdp.send("Emulation.setEmulatedMedia", {"features": []})

            # Settle turn -> quiet minimal summary (Worked for ...), zero capsule border or orb.
            (self.root / "step-done").write_text("ok")
            done = await self.event(ws, "message.done", lambda d: d["thread_id"] == cid)

        msg_id = done["message"]["id"]
        await self.wait(
            f"!q('.msg-wrap.is-streaming') && q('[data-msg-id=\"{msg_id}\"] .activity-fold:not(.is-live)')"
        )
        settled = await self.cdp.eval_js(f"""(() => {{
            const fold = document.querySelector('[data-msg-id="{msg_id}"] .activity-fold');
            const summary = fold.querySelector(':scope > summary');
            const cs = getComputedStyle(summary);
            return {{
                open: fold.open,
                isLive: fold.classList.contains('is-live'),
                label: summary.querySelector('.work-trace-label')?.textContent.trim(),
                hasIndicator: Boolean(summary.querySelector('.work-status-indicator')),
                hasShimmer: Boolean(summary.querySelector('.work-trace-shimmer')),
                borderTopWidth: cs.borderTopWidth,
                backgroundColor: cs.backgroundColor,
                boxShadow: cs.boxShadow,
            }};
        }})()""")
        self.assertFalse(settled["open"], settled)
        self.assertFalse(settled["isLive"], settled)
        self.assertRegex(settled["label"], r"^Worked for ", settled)
        self.assertFalse(settled["hasIndicator"], settled)
        self.assertFalse(settled["hasShimmer"], settled)
        self.assertEqual(settled["borderTopWidth"], "0px", settled)
        self.assertEqual(settled["boxShadow"], "none", settled)

    async def seed_long_reading_thread(self, name):
        """A coordinator thread of long, rewrapping paragraphs; returns its thread id."""
        project = self.new_project(name)
        coord = project["coordinator"]["id"]
        start = datetime.now(timezone.utc) - timedelta(hours=1)
        sentence = "Wrapping words flow differently once the transcript column gets narrower or wider. "
        rows = [
            (
                f"r_{i:03d}", coord, "assistant",
                "\n\n".join(f"Reading line {i:03d}-{p}. " + sentence * 14 for p in range(3)),
                "done", (start + timedelta(seconds=i)).isoformat().replace("+00:00", "Z"),
            )
            for i in range(24)
        ]
        with closing(sqlite3.connect(self.data / "projects.db")) as database, database:
            database.executemany(
                "INSERT INTO messages(id, thread_id, role, content, status, created_at) VALUES (?, ?, ?, ?, ?, ?)",
                rows,
            )
        return coord

    # Reports the block holding the line at the top edge of the transcript and how far into it that line is.
    READING_JS = """(() => {
        const box = document.querySelector('#coordinator-pane #messages-container');
        const top = box.getBoundingClientRect().top;
        for (const block of box.querySelectorAll('.md-block')) {
            const rect = block.getBoundingClientRect();
            if (rect.height && rect.bottom > top) return {
                id: block.closest('[data-msg-id]').dataset.msgId + ':' + block.dataset.blockIdx,
                fraction: Math.round((top - rect.top) / rect.height * 1000) / 1000,
                width: Math.round(box.clientWidth), scrollTop: Math.round(box.scrollTop),
                gap: Math.round(box.scrollHeight - box.clientHeight - box.scrollTop),
            };
        }
        return null;
    })()"""

    async def settle_frames(self):
        await self.cdp.eval_js("new Promise(r => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 50))))")

    async def assert_reading_kept(self, before, label):
        await self.settle_frames()
        after = await self.cdp.eval_js(self.READING_JS)
        self.assertNotEqual(after["width"], before["width"], f"{label}: width did not change {before} {after}")
        self.assertEqual(after["id"], before["id"], f"{label}: {before} -> {after}")
        self.assertLess(abs(after["fraction"] - before["fraction"]), 0.12, f"{label}: {before} -> {after}")
        self.assertGreater(after["gap"], 200, f"{label}: {before} -> {after}")
        return after

    async def test_notes_and_splitter_keep_the_reading_position_in_a_scrolled_transcript(self):
        coord = await self.seed_long_reading_thread("Reading anchor")
        await self.open(1440, 900, thread=coord)
        await self.wait("q('#coordinator-pane #message-list > [data-msg-id=r_023]')")
        # A real wheel gesture takes the transcript off the bottom; script scrolling alone keeps it following.
        await self.cdp.send("Input.dispatchMouseEvent", {
            "type": "mouseWheel", "x": 500, "y": 400, "deltaX": 0, "deltaY": -3000,
        })
        await self.wait("q('#coordinator-pane #messages-container').scrollHeight - q('#coordinator-pane #messages-container').clientHeight - q('#coordinator-pane #messages-container').scrollTop > 500")
        # Scroll into the middle of one paragraph: its first half is already above the viewport.
        await self.cdp.eval_js("""(() => {
            const box = document.querySelector('#coordinator-pane #messages-container');
            const block = box.querySelector('[data-msg-id=r_012] .md-block[data-block-idx="1"]');
            box.scrollTop += block.getBoundingClientRect().top - box.getBoundingClientRect().top + block.offsetHeight * 0.5;
        })()""")
        await self.settle_frames()
        before = await self.cdp.eval_js(self.READING_JS)
        self.assertEqual(before["id"], "r_012:1", before)
        self.assertGreater(before["fraction"], 0.4, before)
        self.assertGreater(before["gap"], 200, before)

        await self.click("#btn-toggle-notes")
        await self.visible("#notes-pane")
        before = await self.assert_reading_kept(before, "open notes")

        handle = await self.cdp.eval_js("""(() => {
            const r = document.querySelector('#notes-splitter').getBoundingClientRect();
            return { x: r.left + r.width / 2, y: r.top + r.height / 2 };
        })()""")
        async def mouse(kind, x):
            await self.cdp.send("Input.dispatchMouseEvent", {
                "type": kind, "button": "left", "x": x, "y": handle["y"], "clickCount": 1, "buttons": 1,
            })
        await mouse("mousePressed", handle["x"])
        x = handle["x"]
        for step in (-60, -60, -60):  # Notes wider, transcript narrower.
            x += step
            await mouse("mouseMoved", x)
            before = await self.assert_reading_kept(before, f"drag notes splitter to {x}")
        for step in (120, 120, 120, 120):  # Notes narrower, transcript wider.
            x += step
            await mouse("mouseMoved", x)
            before = await self.assert_reading_kept(before, f"drag notes splitter to {x}")
        await mouse("mouseReleased", x)
        await self.settle_frames()
        before = await self.cdp.eval_js(self.READING_JS)

        await self.click("#btn-close-notes-pane")
        await self.wait("!q('#notes-pane')?.checkVisibility()")
        await self.assert_reading_kept(before, "close notes")

    async def test_notes_keep_a_bottom_pinned_transcript_pinned(self):
        coord = await self.seed_long_reading_thread("Pinned reading")
        await self.open(1440, 900, thread=coord)
        await self.wait("q('#coordinator-pane #message-list > [data-msg-id=r_023]')")
        await self.settle_frames()
        before = await self.cdp.eval_js(self.READING_JS)
        self.assertLessEqual(before["gap"], 2, before)
        await self.click("#btn-toggle-notes")
        await self.visible("#notes-pane")
        await self.settle_frames()
        opened = await self.cdp.eval_js(self.READING_JS)
        self.assertNotEqual(opened["width"], before["width"], opened)
        self.assertLessEqual(opened["gap"], 2, opened)
        await self.click("#btn-close-notes-pane")
        await self.wait("!q('#notes-pane')?.checkVisibility()")
        await self.settle_frames()
        closed = await self.cdp.eval_js(self.READING_JS)
        self.assertEqual(closed["width"], before["width"], closed)
        self.assertLessEqual(closed["gap"], 2, closed)
        # Still following: a new arrival below keeps the view at the bottom.
        self.assertTrue(await self.cdp.eval_js(
            "document.querySelector('#coordinator-pane #btn-scroll-bottom').classList.contains('hidden')"))

    # The desktop sidebar can fold away (button or Ctrl/Cmd+\); the phone drawer never reads that state.
    SIDEBAR_JS = """(() => {
        const rect = (selector) => document.querySelector(selector).getBoundingClientRect();
        const sidebar = document.querySelector('#sidebar');
        const expand = document.querySelector('#coordinator-pane .sidebar-expand-btn');
        const dot = expand.querySelector('.sidebar-expand-dot');
        return {
            attr: document.documentElement.dataset.sidebarCollapsed || null,
            stored: localStorage.getItem('terrace_sidebar_collapsed'),
            sidebarWidth: Math.round(sidebar.getBoundingClientRect().width),
            sidebarHidden: getComputedStyle(sidebar).visibility === 'hidden',
            paneLeft: Math.round(rect('#coordinator-pane').left),
            paneWidth: Math.round(rect('#coordinator-pane').width),
            expandVisible: expand.checkVisibility(),
            expandLeft: Math.round(expand.getBoundingClientRect().left),
            expandAttention: expand.classList.contains('has-attention'),
            dotShown: getComputedStyle(dot).display !== 'none',
            expandLabel: expand.getAttribute('aria-label'),
            expandExpanded: expand.getAttribute('aria-expanded'),
            collapseExpanded: document.querySelector('#btn-collapse-sidebar').getAttribute('aria-expanded'),
            collapseVisible: document.querySelector('#btn-collapse-sidebar').checkVisibility(),
            vw: innerWidth,
            overflow: document.documentElement.scrollWidth - innerWidth,
        };
    })()"""

    async def sidebar_state(self):
        return await self.cdp.eval_js(self.SIDEBAR_JS)

    def seed_needs_you(self, project):
        """A worker waiting on the user, so the project counts one Needs You item."""
        worker = self.api(f"/api/projects/{project['project']['id']}/threads", "POST", {
            "title": "Clarify pagination", "workspace_mode": "shared", "auto_start": False,
        })["thread"]
        request_id = "req_collapse_dot_1"
        with closing(sqlite3.connect(self.data / "projects.db")) as database, database:
            database.execute(
                """INSERT INTO thread_requests
                   (id, project_id, thread_id, kind, owner, question, source_message_id, status,
                    resolution_summary, notify_coordinator, created_at, updated_at, action)
                   VALUES (?, ?, ?, 'clarification', 'user', ?, '', 'pending', '', 1,
                           '2026-12-16T08:00:00Z', '2026-12-16T08:00:00Z', '')""",
                (request_id, project["project"]["id"], worker["id"], "Should list endpoints return cursor tokens?"),
            )
            database.execute(
                "UPDATE threads SET status='waiting_user', last_summary=?, updated_at='2026-12-16T08:00:00Z' WHERE id=?",
                ("Should list endpoints return cursor tokens?", worker["id"]),
            )
        return worker, request_id

    async def test_desktop_sidebar_collapse_button_shortcut_attention_dot_and_persistence(self):
        project = self.new_project("Fold sidebar")
        coord = project["coordinator"]["id"]
        worker, request_id = self.seed_needs_you(project)
        # Record what the head script left on <html> when the stylesheet link entered <head>.
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {"source": """(() => {
            const observer = new MutationObserver(() => {
                if (!document.head?.querySelector('link[rel=stylesheet]')) return;
                window.collapsedAtStylesheet = document.documentElement.dataset.sidebarCollapsed || null;
                observer.disconnect();
            });
            observer.observe(document, {childList: true, subtree: true});
        })()"""})
        await self.open(1440, 900, thread=coord)
        await self.wait("q('#sidebar-tasks-badges .sidebar-tasks-attention')?.textContent === '1'")
        self.assertIsNone(await self.cdp.eval_js("window.collapsedAtStylesheet"))
        open_state = await self.sidebar_state()
        self.assertEqual((open_state["attr"], open_state["stored"]), (None, None), open_state)
        self.assertGreaterEqual(open_state["sidebarWidth"], 228, open_state)
        self.assertFalse(open_state["sidebarHidden"], open_state)
        self.assertFalse(open_state["expandVisible"], open_state)
        self.assertTrue(open_state["collapseVisible"], open_state)
        self.assertEqual(open_state["collapseExpanded"], "true", open_state)
        # Collapse sits right beside New, and the phone-only close button stays hidden.
        self.assertTrue(await self.cdp.eval_js("""(() => {
            const actions = [...document.querySelectorAll('.sidebar-actions > *')].filter(el => el.checkVisibility());
            return actions.map(el => el.id).join() === 'btn-new-project,btn-collapse-sidebar';
        })()"""))
        self.assertIn("Ctrl/⌘+\\", await self.cdp.eval_js("document.querySelector('#btn-collapse-sidebar').title"))

        await self.click("#btn-collapse-sidebar")
        await self.wait("document.documentElement.dataset.sidebarCollapsed === '1'")
        state = await self.sidebar_state()
        self.assertEqual(state["stored"], "1", state)
        self.assertEqual(state["sidebarWidth"], 0, state)
        self.assertTrue(state["sidebarHidden"], state)
        self.assertEqual(state["paneLeft"], 0, state)
        self.assertEqual(state["paneWidth"], state["vw"], state)
        self.assertEqual(state["overflow"], 0, state)
        self.assertTrue(state["expandVisible"], state)
        self.assertLess(state["expandLeft"], 60, state)
        self.assertEqual(state["expandExpanded"], "false", state)
        # Needs You stays in view: the dot, and the same count in the accessible name.
        self.assertTrue(state["expandAttention"] and state["dotShown"], state)
        self.assertIn("Expand sidebar", state["expandLabel"], state)
        self.assertIn("Needs your input (1)", state["expandLabel"], state)
        self.assertTrue(await self.cdp.eval_js("document.activeElement?.classList.contains('sidebar-expand-btn')"))
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#btn-collapse-sidebar').checkVisibility({visibilityProperty: true})"))

        # The choice survives a reload and the head script has it on <html> before the stylesheet loads.
        await self.cdp.reload()
        await self.visible("#composer-wrap")
        self.assertEqual(await self.cdp.eval_js("window.collapsedAtStylesheet"), "1")
        state = await self.sidebar_state()
        self.assertEqual((state["attr"], state["sidebarWidth"], state["paneLeft"]), ("1", 0, 0), state)
        self.assertEqual(state["paneWidth"], state["vw"], state)
        await self.wait("q('#coordinator-pane .sidebar-expand-btn').classList.contains('has-attention')")

        # Clearing the last Needs You item clears the dot while the sidebar is folded away.
        self.api(f"/api/threads/{worker['id']}/requests/{request_id}/dismiss", "POST", {})
        await self.wait("!q('#coordinator-pane .sidebar-expand-btn').classList.contains('has-attention')")
        state = await self.sidebar_state()
        self.assertFalse(state["dotShown"], state)
        self.assertNotIn("Needs your input", state["expandLabel"], state)

        await self.click("#coordinator-pane .sidebar-expand-btn")
        await self.wait("!document.documentElement.dataset.sidebarCollapsed")
        state = await self.sidebar_state()
        self.assertEqual(state["stored"], "0", state)
        self.assertGreaterEqual(state["sidebarWidth"], 228, state)
        self.assertFalse(state["sidebarHidden"], state)
        self.assertEqual(state["paneLeft"], state["sidebarWidth"], state)
        self.assertFalse(state["expandVisible"], state)
        self.assertEqual(await self.cdp.eval_js("document.activeElement?.id"), "btn-collapse-sidebar")

        # Ctrl+\ and Cmd+\ fold and unfold it from the composer without touching the draft.
        await self.focus("#composer-input")
        await self.fill("#composer-input", "draft stays")
        for modifiers in (2, 4):
            await self.press("\\", 220, modifiers=modifiers)
            await self.wait("document.documentElement.dataset.sidebarCollapsed === '1'")
            self.assertEqual((await self.sidebar_state())["stored"], "1")
            await self.press("\\", 220, modifiers=modifiers)
            await self.wait("!document.documentElement.dataset.sidebarCollapsed")
            self.assertEqual((await self.sidebar_state())["stored"], "0")
        # Other modifier combinations are left alone, so Shift+Ctrl+\ and a bare backslash do nothing.
        await self.press("\\", 220, modifiers=2 | 8)
        await self.press("\\", 220)
        await self.settle_frames()
        self.assertIsNone((await self.sidebar_state())["attr"])
        await self.wait("val('#composer-input') === 'draft stays'")

    async def test_collapsed_sidebar_gives_split_conversations_and_notes_the_width(self):
        project = self.new_project("Fold split")
        coord = project["coordinator"]["id"]
        worker = self.api(f"/api/projects/{project['project']['id']}/threads", "POST", {
            "title": "Side task", "workspace_mode": "shared", "auto_start": False,
        })["thread"]
        await self.open(1440, 900, thread=worker["id"])
        await self.wait("q('#app').classList.contains('has-conversation-split') && q('#worker-pane').checkVisibility()")
        measure = """(() => {
            const w = (selector) => document.querySelector(selector).getBoundingClientRect();
            const visible = (selector) => document.querySelector(selector).checkVisibility();
            const notes = document.querySelector('#notes-pane');
            return {
                sidebar: Math.round(w('#sidebar').width), coordinator: Math.round(w('#coordinator-pane').width),
                worker: Math.round(w('#worker-pane').width), coordinatorLeft: Math.round(w('#coordinator-pane').left),
                workerRight: Math.round(w('#worker-pane').right), vw: innerWidth,
                notesWidth: notes.checkVisibility() ? Math.round(notes.getBoundingClientRect().width) : 0,
                notesRight: notes.checkVisibility() ? Math.round(notes.getBoundingClientRect().right) : 0,
                coordinatorExpand: visible('#coordinator-pane .sidebar-expand-btn'),
                workerExpand: visible('#worker-pane .sidebar-expand-btn'),
                overflow: document.documentElement.scrollWidth - innerWidth,
            };
        })()"""
        before = await self.cdp.eval_js(measure)
        self.assertGreater(before["sidebar"], 200, before)
        self.assertFalse(before["coordinatorExpand"] or before["workerExpand"], before)

        await self.click("#btn-collapse-sidebar")
        await self.wait("document.documentElement.dataset.sidebarCollapsed === '1'")
        await self.settle_frames()
        folded = await self.cdp.eval_js(measure)
        self.assertEqual((folded["sidebar"], folded["coordinatorLeft"], folded["workerRight"]), (0, 0, folded["vw"]), folded)
        self.assertGreater(folded["coordinator"] + folded["worker"], before["coordinator"] + before["worker"] + 200, folded)
        # Only the leftmost conversation carries the way back.
        self.assertTrue(folded["coordinatorExpand"], folded)
        self.assertFalse(folded["workerExpand"], folded)
        self.assertEqual(folded["overflow"], 0, folded)

        # Notes docked on the right take the space as well and stay inside the window.
        await self.click("#btn-toggle-notes")
        await self.visible("#notes-pane")
        await self.settle_frames()
        with_notes = await self.cdp.eval_js(measure)
        self.assertEqual(with_notes["notesRight"], with_notes["vw"], with_notes)
        self.assertEqual((with_notes["sidebar"], with_notes["coordinatorLeft"]), (0, 0), with_notes)
        self.assertEqual(with_notes["overflow"], 0, with_notes)
        await self.click("#coordinator-pane .sidebar-expand-btn")
        await self.wait("!document.documentElement.dataset.sidebarCollapsed")
        await self.settle_frames()
        reopened = await self.cdp.eval_js(measure)
        self.assertGreater(reopened["sidebar"], 200, reopened)
        self.assertEqual((reopened["coordinatorLeft"], reopened["notesRight"]), (reopened["sidebar"], reopened["vw"]), reopened)
        self.assertEqual(reopened["overflow"], 0, reopened)

        # With one conversation maximized the worker is the leftmost pane and leads with the way back.
        await self.click("#btn-collapse-sidebar")
        await self.wait("document.documentElement.dataset.sidebarCollapsed === '1'")
        await self.click("#btn-toggle-notes")
        await self.wait("!q('#notes-pane')?.checkVisibility()")
        await self.cdp.eval_js("document.querySelector('#btn-maximize-worker-pane').click()")
        await self.wait("q('#app').classList.contains('is-worker-maximized')")
        await self.visible("#worker-pane .sidebar-expand-btn")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#coordinator-pane').checkVisibility()"))

    async def test_sidebar_collapse_keeps_the_reading_position_and_the_bottom_pin(self):
        coord = await self.seed_long_reading_thread("Fold reading")
        await self.open(1440, 900, thread=coord)
        await self.wait("q('#coordinator-pane #message-list > [data-msg-id=r_023]')")
        await self.settle_frames()
        pinned = await self.cdp.eval_js(self.READING_JS)
        self.assertLessEqual(pinned["gap"], 2, pinned)
        # Pinned to the bottom: stays pinned through fold and unfold.
        await self.click("#btn-collapse-sidebar")
        await self.wait("document.documentElement.dataset.sidebarCollapsed === '1'")
        await self.settle_frames()
        folded = await self.cdp.eval_js(self.READING_JS)
        self.assertNotEqual(folded["width"], pinned["width"], folded)
        self.assertLessEqual(folded["gap"], 2, folded)
        await self.click("#coordinator-pane .sidebar-expand-btn")
        await self.wait("!document.documentElement.dataset.sidebarCollapsed")
        await self.settle_frames()
        unfolded = await self.cdp.eval_js(self.READING_JS)
        self.assertEqual(unfolded["width"], pinned["width"], unfolded)
        self.assertLessEqual(unfolded["gap"], 2, unfolded)

        # Scrolled up into the middle of a paragraph: the line being read does not move.
        await self.cdp.send("Input.dispatchMouseEvent", {
            "type": "mouseWheel", "x": 700, "y": 400, "deltaX": 0, "deltaY": -3000,
        })
        await self.wait("q('#coordinator-pane #messages-container').scrollHeight - q('#coordinator-pane #messages-container').clientHeight - q('#coordinator-pane #messages-container').scrollTop > 500")
        await self.cdp.eval_js("""(() => {
            const box = document.querySelector('#coordinator-pane #messages-container');
            const block = box.querySelector('[data-msg-id=r_012] .md-block[data-block-idx="1"]');
            box.scrollTop += block.getBoundingClientRect().top - box.getBoundingClientRect().top + block.offsetHeight * 0.5;
        })()""")
        await self.settle_frames()
        before = await self.cdp.eval_js(self.READING_JS)
        self.assertEqual(before["id"], "r_012:1", before)
        self.assertGreater(before["fraction"], 0.4, before)
        self.assertGreater(before["gap"], 200, before)

        await self.click("#btn-collapse-sidebar")
        await self.wait("document.documentElement.dataset.sidebarCollapsed === '1'")
        before = await self.assert_reading_kept(before, "collapse sidebar")
        await self.focus("#composer-input")
        await self.press("\\", 220, modifiers=2)
        await self.wait("!document.documentElement.dataset.sidebarCollapsed")
        before = await self.assert_reading_kept(before, "expand sidebar with Ctrl+\\")
        await self.press("\\", 220, modifiers=4)
        await self.wait("document.documentElement.dataset.sidebarCollapsed === '1'")
        await self.assert_reading_kept(before, "collapse sidebar with Cmd+\\")

    async def test_project_command_unfolds_a_collapsed_desktop_sidebar_and_focuses_the_switcher(self):
        project = self.new_project("Fold slash")
        coord = project["coordinator"]["id"]
        await self.open(1440, 900, thread=coord)
        await self.click("#btn-collapse-sidebar")
        await self.wait("document.documentElement.dataset.sidebarCollapsed === '1'")
        await self.focus("#composer-input")
        await self.fill("#composer-input", "/project")
        await self.visible("#composer-slash-menu")
        await self.press("Enter", 13)
        await self.wait("!document.documentElement.dataset.sidebarCollapsed")
        await self.wait("q('#project-switcher-popover').checkVisibility() && q('#project-switcher-popover').contains(document.activeElement)")
        state = await self.sidebar_state()
        self.assertFalse(state["sidebarHidden"], state)
        self.assertGreaterEqual(state["sidebarWidth"], 228, state)
        self.assertEqual(state["stored"], "0", state)

    async def test_single_pane_notes_on_a_collapsed_desktop_sidebar_lead_with_the_expand_button(self):
        project = self.new_project("Fold notes single")
        coord = project["coordinator"]["id"]
        self.seed_needs_you(project)
        await self.open(860, 900, thread=coord)
        await self.wait("q('#sidebar-tasks-badges .sidebar-tasks-attention')?.textContent === '1'")
        await self.click("#btn-collapse-sidebar")
        await self.wait("document.documentElement.dataset.sidebarCollapsed === '1'")
        await self.click("#btn-toggle-notes")
        await self.wait("q('#app').classList.contains('is-notes-single') && q('#notes-pane').checkVisibility()")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#coordinator-pane').checkVisibility()"))
        await self.wait("q('#btn-notes-expand-sidebar').checkVisibility()")
        notes_expand = await self.cdp.eval_js("""(() => {
            const button = document.querySelector('#btn-notes-expand-sidebar');
            const back = document.querySelector('#btn-notes-back').getBoundingClientRect();
            return {
                attention: button.classList.contains('has-attention'),
                dot: getComputedStyle(button.querySelector('.sidebar-expand-dot')).display !== 'none',
                label: button.getAttribute('aria-label'),
                before: button.getBoundingClientRect().right <= back.left + 1,
            };
        })()""")
        self.assertTrue(notes_expand["attention"] and notes_expand["dot"] and notes_expand["before"], notes_expand)
        self.assertIn("Expand sidebar", notes_expand["label"], notes_expand)
        self.assertIn("Needs your input (1)", notes_expand["label"], notes_expand)
        await self.click("#btn-notes-expand-sidebar")
        await self.wait("!document.documentElement.dataset.sidebarCollapsed")
        self.assertEqual((await self.sidebar_state())["stored"], "0")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#btn-notes-expand-sidebar').checkVisibility()"))

    async def test_notes_expand_button_stays_out_of_docked_notes(self):
        project = self.new_project("Fold notes docked")
        coord = project["coordinator"]["id"]
        await self.open(1440, 900, thread=coord)
        await self.click("#btn-collapse-sidebar")
        await self.wait("document.documentElement.dataset.sidebarCollapsed === '1'")
        await self.click("#btn-toggle-notes")
        await self.visible("#notes-pane")
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#app').classList.contains('is-notes-single')"))
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#btn-notes-expand-sidebar').checkVisibility()"))
        self.assertTrue(await self.cdp.eval_js("document.querySelector('#coordinator-pane .sidebar-expand-btn').checkVisibility()"))

    async def test_compact_notes_keep_ctrl_backslash_inside_the_notes(self):
        project = self.new_project("Fold notes compact")
        coord = project["coordinator"]["id"]
        await self.open(1100, 900, thread=coord)
        await self.click("#btn-toggle-notes")
        await self.visible("#notes-pane")
        handle = await self.cdp.eval_js("""(() => {
            const r = document.querySelector('#notes-splitter').getBoundingClientRect();
            return { x: r.left + r.width / 2, y: r.top + r.height / 2 };
        })()""")
        async def mouse(kind, x):
            await self.cdp.send("Input.dispatchMouseEvent", {
                "type": kind, "button": "left", "x": x, "y": handle["y"], "clickCount": 1, "buttons": 1,
            })
        await mouse("mousePressed", handle["x"])
        await mouse("mouseMoved", handle["x"] + 300)
        await mouse("mouseReleased", handle["x"] + 300)
        await self.wait("q('#notes-pane').getBoundingClientRect().width < 528")
        await self.settle_frames()
        self.assertIsNone((await self.sidebar_state())["attr"])
        await self.focus("#dock-notes")
        for modifiers in (2, 4):
            await self.press("\\", 220, modifiers=modifiers)
            await self.settle_frames()
            state = await self.sidebar_state()
            self.assertIsNone(state["attr"], state)
            self.assertIsNone(state["stored"], state)

    async def test_phone_drawer_ignores_the_desktop_collapsed_preference(self):
        project = self.new_project("Fold phone")
        coord = project["coordinator"]["id"]
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {
            "source": "localStorage.setItem('terrace_sidebar_collapsed', '1')",
        })
        await self.open(390, 844, mobile=True, thread=coord)
        self.assertEqual(await self.cdp.eval_js("document.documentElement.dataset.sidebarCollapsed"), "1")
        closed = await self.cdp.eval_js("""(() => {
            const sidebar = document.querySelector('#sidebar');
            return {
                open: sidebar.classList.contains('open'), expand: document.querySelector('#coordinator-pane .sidebar-expand-btn').checkVisibility(),
                overflow: document.documentElement.scrollWidth - innerWidth,
                paneWidth: Math.round(document.querySelector('#coordinator-pane').getBoundingClientRect().width),
            };
        })()""")
        self.assertEqual(closed, {"open": False, "expand": False, "overflow": 0, "paneWidth": 390})
        # The shortcut is for the desktop sidebar only.
        await self.focus("#composer-input")
        await self.press("\\", 220, modifiers=2)
        await self.settle_frames()
        self.assertEqual(await self.cdp.eval_js("document.documentElement.dataset.sidebarCollapsed"), "1")
        self.assertEqual(await self.cdp.eval_js("localStorage.getItem('terrace_sidebar_collapsed')"), "1")

        await self.click("#btn-toggle-sidebar", touch=True)
        await self.wait("q('#sidebar.open')?.getBoundingClientRect().left >= 0 && getComputedStyle(q('#sidebar')).visibility === 'visible'")
        drawer = await self.cdp.eval_js("""(() => {
            const rect = document.querySelector('#sidebar').getBoundingClientRect();
            return {
                width: Math.round(rect.width), left: Math.round(rect.left),
                collapseShown: document.querySelector('#btn-collapse-sidebar').checkVisibility(),
                closeShown: document.querySelector('#btn-close-sidebar').checkVisibility(),
                newShown: document.querySelector('#btn-new-project').checkVisibility(),
            };
        })()""")
        self.assertEqual(drawer, {"width": 300 if 390 * 0.86 > 300 else round(390 * 0.86), "left": 0,
                                  "collapseShown": False, "closeShown": True, "newShown": True})
        await self.click("#btn-close-sidebar", touch=True)
        await self.wait("!q('#sidebar.open')")
        # Back on a desktop width the preference applies again.
        await self.cdp.set_viewport(1440, 900, mobile=False)
        await self.wait("window.innerWidth === 1440 && getComputedStyle(q('#sidebar')).visibility === 'hidden'")
        state = await self.sidebar_state()
        self.assertEqual((state["sidebarWidth"], state["paneLeft"], state["expandVisible"]), (0, 0, True), state)
