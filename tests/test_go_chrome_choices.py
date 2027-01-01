"""Choice prompts through the Go server, MCP bridge and browser."""

from __future__ import annotations

import base64
import os
import sqlite3
from contextlib import closing
from pathlib import Path

from tests.go_chrome_harness import GoChromeTest


class GoChromeChoicesTest(GoChromeTest):
    async def test_choice_desktop(self):
        await self.verify_choices(1440, 900, mobile=False)

    async def test_choice_mobile(self):
        await self.verify_choices(390, 844, mobile=True)

    async def test_choice_anchor_across_two_native_steers(self):
        pi = self.root / "missing-pi"
        pi.write_text((Path(__file__).parent / "fixtures/pi_choice_steer.py").read_text())
        pi.chmod(0o700)
        workspace = self.scan / "report"
        workspace.mkdir()
        project = self.api("/api/projects", "POST", {
            "name": "Report", "workspace_path": str(workspace), "coordinator_driver": "pi",
        })
        thread = project["coordinator"]["id"]
        path = f"/api/threads/{thread}"
        await self.open(thread=thread)
        self.api(path + "/messages", "POST", {"content": "Prepare report"})
        await self.wait("q('.is-streaming .activity-fold')")
        self.api(path + "/messages", "POST", {"content": "Keep it brief", "mode": "steer"})
        await self.wait("q('.msg-wrap:not(.is-streaming) .choice-option')")
        await self.click('.choice-option[data-option-id="opt_2"]')
        rows = """[...document.querySelectorAll('#message-list .msg-wrap')].map(row => [
            row.querySelector('.msg-bubble')?.textContent.trim() ?? null,
            row.querySelector('.choice-card')?.dataset.state ?? null,
        ])"""
        for mobile in (False, True):
            if mobile:
                await self.cdp.set_viewport(390, 844, mobile=True)
                await self.cdp.reload()
            # A warm boot can paint cached messages before loading the cards.
            await self.wait("q('#conn-dot.ok') && q('.choice-card[data-state=completed]') && !q('.msg-wrap.is-streaming') && "
                            "q('#message-list').innerText.includes('Table ready.')")
            self.assertEqual(await self.cdp.eval_js(rows), [
                ["Prepare report", None], [None, "completed"], ["Keep it brief", None], ["Table ready.", None],
            ])
        detail = self.api(path)
        _, anchor, _, answer, reply = detail["messages"]
        self.assertEqual(detail["choices"][0]["source_message_id"], anchor["id"])
        self.assertEqual(answer["choice_request_id"], detail["choices"][0]["id"])
        self.assertNotEqual(anchor["id"], reply["id"])

    async def test_legacy_choice_search_and_reply(self):
        (self.root / "choice-mode").touch()
        thread = self.new_project("Report format")["coordinator"]["id"]
        path = f"/api/threads/{thread}"
        await self.open(thread=thread)
        self.api(path + "/messages", "POST", {"content": "Plan the report"})
        await self.wait("q('.msg-wrap:not(.is-streaming) .choice-option') && !q('#btn-stop').checkVisibility()")
        await self.click('.choice-option[data-option-id="opt_2"]')
        await self.wait("q('#messages-container').textContent.includes('The report will use your selection')")
        answer = next(m for m in self.api(path)["messages"] if m["role"] == "user" and m["content"] == "Table")
        mid = answer["id"]
        # Simulate a historical input with the original server-written hidden context.
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.execute("UPDATE messages SET cause_json=json_remove(cause_json, '$.choice_request_id') WHERE id=?", (mid,))
        self.assertNotIn("choice_request_id", next(m for m in self.api(path)["messages"] if m["id"] == mid))
        await self.cdp.reload()
        card = f'.choice-card[data-msg-id="{mid}"]'
        await self.wait(f"q('{card}') && q('#conn-dot.ok')")
        self.assertEqual(await self.cdp.eval_js("document.querySelectorAll('#messages-container .role-user').length"), 1)

        await self.press("k", 75, modifiers=2)
        await self.fill("#quickjump-input", "Table")
        await self.click(f'#quickjump-messages [data-message-id="{mid}"]')
        await self.wait(f"q('{card}.message-search-highlight') === document.activeElement")
        self.api(path + "/messages", "POST", {"content": "Table", "reply_to": {"message_id": mid, "excerpt": "Table"}})
        await self.wait("q('.role-user .msg-reply-quote') && !q('#btn-stop').checkVisibility()")
        await self.click(".role-user .msg-reply-quote")
        await self.wait(f"q('{card}.reply-jump-flash')")
        self.assertEqual(await self.cdp.eval_js("document.querySelectorAll('#messages-container .role-user').length"), 2)

    async def test_choice_failed_answer_and_late_dismissal(self):
        (self.root / "choice-mode").touch()
        thread = self.new_project("Report layout")["coordinator"]["id"]
        await self.open(thread=thread)
        self.api(f"/api/threads/{thread}/messages", "POST", {"content": "Plan the report"})
        await self.wait("q('.msg-wrap:not(.is-streaming) .choice-option') && !q('#btn-stop').checkVisibility()")

        await self.cdp.eval_js("""(async () => {
            window.choices = await import('./static/app/choices.js');
            window.actions = (await import('./static/app/approvals.js')).pendingLegacyRequestActions;
            const realFetch = window.fetch;
            window.fetch = async (url, init) => {
                if (String(url).endsWith('/answer')) return new Response('{}', {status: 503});
                const response = await realFetch(url, init);
                if (String(url).endsWith('/dismiss')) {
                    await new Promise(resolve => { window.releaseDismiss = resolve; });
                }
                return response;
            };
        })()""")
        await self.click(".choice-option")
        await self.wait("q('#toast-container .toast') && !q('.choice-option').disabled")
        self.assertFalse(await self.cdp.eval_js("""!!document.querySelector('.choice-option[aria-checked=true]')"""))

        # Ignore keys from descendants that aren't option rows.
        self.assertTrue(await self.cdp.eval_js("""document.querySelector('.choice-label').dispatchEvent(
            new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true, cancelable: true }))"""))
        await self.focus(".choice-option")
        await self.press("ArrowDown", 40)
        await self.wait("document.activeElement.dataset.optionId === 'opt_2'")

        # The WS update lands first. Evict the thread before the POST returns.
        await self.click("#attention-dismiss")
        await self.wait("window.releaseDismiss && q('.choice-card[data-state=dismissed]')")
        await self.cdp.eval_js(f"window.choices.forgetChoices('{thread}'); window.releaseDismiss()")
        await self.wait("window.actions.size === 0")
        self.assertFalse(await self.cdp.eval_js(f"window.choices.choicesByThread.has('{thread}')"))

    async def verify_choices(self, width, height, *, mobile):
        (self.root / "choice-mode").touch()
        project = self.new_project("Weekly reports")
        thread = project["coordinator"]["id"]
        path = f"/api/threads/{thread}"
        await self.open(width, height, mobile=mobile, thread=thread)
        pending = '.choice-card[data-state="pending"]'
        completed = '.choice-card[data-state="completed"]'
        device = "mobile" if mobile else "desktop"

        async def snapshots(state):
            for theme, lang in (("light", "en"), ("dark", "zh-CN")):
                await self.choose_theme(theme, via_js=True)
                if await self.cdp.eval_js(f"document.documentElement.lang !== '{lang}'"):
                    await self.cdp.eval_js("document.getElementById('btn-lang').click()")
                await self.wait(f"document.documentElement.lang === '{lang}' && document.documentElement.dataset.theme === '{theme}'")
                await self.cdp.eval_js("""Promise.all(document.getAnimations()
                    .filter(a => Number.isFinite(a.effect?.getComputedTiming().endTime))
                    .map(a => a.finished.catch(() => {})))""")
                if state != "settled":
                    await self.wait(f"q('{pending} .choice-badge').textContent === '{'Recommended' if lang == 'en' else '推荐'}'")
                    await self.wait("q('#attention-jump').checkVisibility() && q('#attention-dismiss').checkVisibility() && !q('#attention-reply').checkVisibility()")
                    self.assertTrue(await self.cdp.eval_js("""[...document.querySelectorAll('.choice-option')].every(
                        el => el.getBoundingClientRect().height >= 44 && el.scrollWidth <= el.clientWidth) &&
                        document.querySelector('#attention-banner').getBoundingClientRect().height < 55"""))
                self.assertTrue(await self.cdp.eval_js("""[document.documentElement, ...document.querySelectorAll('.choice-card')]
                    .every(el => el.scrollWidth <= el.clientWidth)"""))
                if dest := os.environ.get("TERRACE_CAPTURE_CHOICE_SCREENSHOTS"):
                    await self.wait("!q('#toast-container .toast')")
                    png = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
                    out = Path(dest)
                    out.mkdir(parents=True, exist_ok=True)
                    (out / f"{device}-{theme}-{state}.png").write_bytes(base64.b64decode(png["data"]))

        async def ask(prompt):
            self.api(path + "/messages", "POST", {"content": prompt})
            # Wait for the streaming row to settle before computing touch coordinates.
            await self.wait(f"q('.msg-wrap:not(.is-streaming) {pending} .choice-option') && q('#attention-jump').checkVisibility() && !q('#btn-stop').checkVisibility()")
            await self.cdp.eval_js("""new Promise(resolve => requestAnimationFrame(() =>
                requestAnimationFrame(() => resolve(true))))""")

        async def assert_single_answer():
            await self.wait(f"q('{completed} .choice-summary') && q('#messages-container').textContent.includes('The report will use your selection')")
            self.assertEqual(await self.cdp.eval_js("""(() => {
                const card = document.querySelector('.choice-card[data-state=completed]');
                const next = card.closest('.msg-wrap').nextElementSibling;
                return [card.querySelector('.choice-summary').textContent,
                        document.querySelectorAll('#messages-container .msg-wrap.role-user').length,
                        next?.matches('.msg-wrap.role-assistant') && next.textContent.includes('The report will use your selection')];
            })()"""), ["✓Table", 1, True])

        await ask("Plan the report")
        await snapshots("single")
        await self.click("#attention-jump", touch=mobile)
        await self.cdp.eval_js("""(() => {
            const realFetch = window.fetch;
            window.choicePosts = 0;
            window.duplicateChoiceBubble = false;
            new MutationObserver(() => {
                if (document.querySelectorAll('#messages-container .msg-wrap.role-user').length > 1) {
                    window.duplicateChoiceBubble = true;
                }
            }).observe(document.querySelector('#messages-container'), {childList: true, subtree: true});
            window.fetch = (url, init) => {
                if (String(url).endsWith('/answer') && init?.method === 'POST') window.choicePosts++;
                return realFetch(url, init);
            };
            const row = document.querySelector('.choice-option[data-option-id=opt_2]');
            row.addEventListener('click', () => {
                const card = row.closest('.choice-card');
                window.choiceBusy = card.getAttribute('aria-busy') === 'true' &&
                    [...card.querySelectorAll('button, input')].every(el => el.disabled);
                row.click();
            }, {once: true});
        })()""")
        await self.click(pending + ' [data-option-id="opt_2"]', touch=mobile)
        await self.wait(f"q('{completed} .choice-summary')?.textContent.includes('Table') && !q('#attention-banner').checkVisibility()")
        await self.wait("q('#messages-container').textContent.includes('The report will use your selection')")
        self.assertFalse(await self.cdp.eval_js(f"!!document.querySelector('{completed} button')"))
        self.assertEqual(await self.cdp.eval_js("[window.choiceBusy, window.choicePosts, window.duplicateChoiceBubble]"),
                         [True, 1, False])
        await assert_single_answer()
        detail = self.api(path)
        answer_rows = [m for m in detail["messages"] if m["role"] == "user" and m["content"] == "Table"]
        self.assertEqual([m.get("choice_request_id") for m in answer_rows], [detail["choices"][0]["id"]])
        await snapshots("settled")
        await self.cdp.reload()
        await self.wait("q('#conn-dot.ok')")
        await self.cdp.eval_js("window.TerraceI18n.setLang('en')")
        await assert_single_answer()
        await ask("Choose sections")
        await self.wait("q('.choice-submit').disabled")
        await self.click('.choice-option[data-option-id="opt_1"]', touch=mobile)
        await self.click(".choice-other", touch=mobile)
        await self.fill(".choice-input", "Milestones")
        await self.wait("q('.choice-input').value === 'Milestones' && !q('.choice-submit').disabled")
        if mobile:
            await self.wait("getComputedStyle(q('.choice-input')).fontSize === '16px'")
        await self.cdp.eval_js("document.querySelector('.choice-card[data-state=pending]').scrollIntoView({block: 'center'})")
        await snapshots("multi")
        await self.wait("q('.choice-input').value === 'Milestones' && q('.choice-option').getAttribute('aria-pressed') === 'true'")
        if mobile:
            await self.click(".choice-submit", touch=True)
        else:
            await self.focus(".choice-input")
            await self.press("Enter", 13)
        await self.wait(f"!q('{pending}') && document.querySelectorAll('{completed}').length === 2")
        cards = self.api(path)["choices"]
        answer = cards[1]["choice"]["answer"]
        self.assertEqual((answer["selected_ids"], answer["other_text"]), (["opt_1"], "Milestones"))
        await self.wait("q('#messages-container').textContent.split('The report will use your selection').length === 3 && !q('#btn-stop').checkVisibility()")
        self.assertEqual(await self.cdp.eval_js("document.querySelectorAll('#messages-container .msg-wrap.role-user').length"), 2)
        await ask("Another format")
        await self.fill("#composer-input", "Use a chart instead")
        await self.click("#btn-send", touch=mobile)
        await self.wait("q('.choice-card[data-state=dismissed]') && !q('#attention-banner').checkVisibility()")
        await self.wait("q('#messages-container').textContent.includes('I will follow your latest message')")
        self.assertEqual(self.api(path)["choices"][-1]["resolution_summary"], "Superseded by user message")
        self.assertTrue(await self.cdp.eval_js("""[...document.querySelectorAll('#messages-container .msg-wrap.role-user')]
            .some(row => row.textContent.includes('Use a chart instead'))"""))
        await ask("Another format")
        await self.click("#attention-dismiss", touch=mobile)
        await self.wait("document.querySelectorAll('.choice-card[data-state=dismissed]').length === 2")
        self.assertFalse(await self.cdp.eval_js("!!document.querySelector('.choice-card button')"))
        await ask("Another format")
        await self.click("#attention-jump", touch=mobile)
        await self.wait("document.activeElement?.classList.contains('choice-option')")
        await self.click(".choice-other", touch=mobile)
        await self.fill(".choice-input", "A <b>custom</b> answer")
        await self.press("Enter", 13)
        await self.wait(f"!q('{pending}') && document.querySelectorAll('{completed}').length === 3")
        self.assertTrue(await self.cdp.eval_js("""[...document.querySelectorAll('.choice-summary')].some(
            el => el.textContent.includes('A <b>custom</b> answer') && !el.querySelector('b'))"""))
