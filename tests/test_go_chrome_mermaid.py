"""Mermaid through the embedded server, Markdown preview and transcript."""

import sqlite3
from contextlib import closing
from pathlib import Path

from tests import go_chrome_harness


SOURCE = 'flowchart LR\n A["输入 & 数据<br/>第一步"] --> B["处理\\n(a + b)"] --> C["输出结果"]\n'
FENCE = "```mermaid\n" + SOURCE


class GoChromeMermaidTest(go_chrome_harness.GoChromeTest):
    async def test_mermaid_stream_settles(self):
        tid = self.new_project("Diagrams")["coordinator"]["id"]
        await self.open(thread=tid)
        self.set_reply(FENCE + "```", hold=True)
        (self.root / "stream.md").write_text(FENCE)
        try:
            self.api(f"/api/threads/{tid}/messages", "POST", {"content": "Show a chart"})
            await self.wait("q('.is-streaming .md-mermaid pre')?.checkVisibility()")
            self.assertFalse(await self.cdp.eval_js("""!!document.querySelector(
                '.md-mermaid svg, .md-mermaid-error:not([hidden]), iframe[srcdoc*="mermaid"]')"""))
        finally:
            (self.root / "release").touch()
        await self.wait("!q('.is-streaming') && q('.md-block .md-mermaid svg foreignObject')?.checkVisibility()")

    async def test_mermaid_preview(self):
        tid = self.new_project("Diagrams")["coordinator"]["id"]
        await self.open(thread=tid)
        await self.fill("#composer-input", FENCE)
        await self.click("#btn-composer-md")
        await self.click("#btn-composer-preview")
        await self.wait("q('.md-mermaid pre')?.checkVisibility()")
        self.assertFalse(await self.cdp.eval_js("""!!document.querySelector(
            '.md-mermaid svg, .md-mermaid-error:not([hidden]), iframe[srcdoc*="mermaid"]')"""))

        await self.click("#btn-composer-preview")
        await self.fill("#composer-input", FENCE + "```")
        await self.click("#btn-composer-preview")
        await self.wait("q('.md-mermaid svg, .md-mermaid-error:not([hidden])')")
        metrics = await self.cdp.eval_js("""(() => {
            const svg = document.querySelector('.md-mermaid svg');
            const label = svg?.querySelector('foreignObject');
            const box = svg?.getBoundingClientRect();
            return [box?.width > 0, box?.height > 0, label?.checkVisibility(),
                label?.textContent, svg?.querySelectorAll('foreignObject br').length === 2,
                label?.firstElementChild.scrollHeight <= label?.height.baseVal.value + 1,
                !document.querySelector('.error-icon, .error-text, .md-mermaid-error:not([hidden])')];
        })()""")
        self.assertEqual(metrics, [True, True, True, "输入 & 数据第一步", True, True, True])
        self.assertEqual(await self.cdp.eval_js("document.querySelector('.lang-mermaid').textContent"), SOURCE)
        # The engine frame names its scripts by absolute URL; Firefox cannot resolve 'self' inside about:srcdoc.
        srcdoc = await self.cdp.eval_js("document.querySelector('iframe[srcdoc*=\"mermaid\"]').srcdoc")
        vendor = f"{self.browser_base}/static/vendor/mermaid"
        self.assertIn(f"script-src {vendor}/mermaid.min.js {vendor}/html-labels.min.js;", srcdoc)
        self.assertIn(f'<script src="{vendor}/mermaid.min.js?v=13.0.0"></script>', srcdoc)
        self.assertIn(f'<script src="{vendor}/html-labels.min.js?v=13.0.0"></script>', srcdoc)
        self.assertIn("default-src 'none'", srcdoc)
        self.assertNotIn("'self'", srcdoc)
        await self.cdp.eval_js("""Object.defineProperty(navigator, 'clipboard', {
            value: {writeText: async value => { window.copiedSource = value; }}
        }) && true""")
        await self.click('.md-mermaid [data-action="copy"]')
        self.assertEqual(await self.cdp.eval_js("window.copiedSource"), SOURCE)
        await self.click('.md-mermaid [data-action="toggle"]')
        await self.wait("q('.md-mermaid pre').checkVisibility() && !q('.md-mermaid svg').checkVisibility()")
        await self.click('.md-mermaid [data-action="toggle"]')
        await self.click('.md-mermaid-viewport')
        await self.wait("q('dialog[open] .md-mermaid-stage svg foreignObject') && q('dialog[open]').contains(document.activeElement)")
        await self.cdp.eval_js("""document.addEventListener("click", async event => {
            if (event.target.download !== "diagram.svg") return;
            event.preventDefault();
            window.downloaded = await (await fetch(event.target.href)).text();
        }, true)""")
        await self.click('.md-mermaid-dialog [aria-label="Download SVG"]')
        await self.wait("window.downloaded?.includes('<foreignObject') && window.downloaded.includes('输入')")
        await self.click('.md-mermaid-dialog [aria-label="100%"]')
        await self.click('.md-mermaid-dialog [aria-label="Zoom in"]')
        await self.wait("q('.md-mermaid-dialog output').value === '125%'")
        await self.click('.md-mermaid-dialog [aria-label="Zoom out"]')
        await self.wait("q('.md-mermaid-dialog output').value === '100%'")
        await self.cdp.send("Input.dispatchMouseEvent", {
            "type": "mouseWheel", "x": 500, "y": 400, "deltaX": 0, "deltaY": -100,
        })
        await self.wait("q('.md-mermaid-dialog output').value === '115%'")
        transform = "document.querySelector('.md-mermaid-stage svg').style.transform"
        before = await self.cdp.eval_js(transform)
        for kind, x in [("mousePressed", 500), ("mouseMoved", 580), ("mouseReleased", 580)]:
            await self.cdp.send("Input.dispatchMouseEvent", {
                "type": kind, "button": "left", "x": x, "y": 400, "clickCount": 1,
            })
        self.assertNotEqual(before, await self.cdp.eval_js(transform))
        await self.click('.md-mermaid-dialog [aria-label="Fit"]')
        await self.press("Escape", 27)
        await self.wait("!q('.md-mermaid-dialog') && document.activeElement === q('.md-mermaid-viewport')")
        await self.click('.md-mermaid [data-action="zoom"]')
        await self.click('.md-mermaid-dialog [aria-label="Close"]')
        await self.wait("!q('.md-mermaid-dialog')")
        await self.choose_theme("light", via_js=True)
        await self.wait("q('.md-mermaid[data-rendered-theme=light] svg')")
        color = "getComputedStyle(document.querySelector('.md-mermaid svg rect')).fill"
        light = await self.cdp.eval_js(color)
        await self.choose_theme("dark", via_js=True)
        await self.wait("q('.md-mermaid[data-rendered-theme=dark] svg foreignObject')")
        self.assertNotEqual(light, await self.cdp.eval_js(color))
        urls = [url for _, url in self.cdp.network_requests if "/vendor/mermaid/" in url]
        self.assertCountEqual(urls, [f"{self.browser_base}/static/vendor/mermaid/{name}.min.js?v=13.0.0"
                                     for name in ("mermaid", "html-labels")])

    async def test_mermaid_chat_and_file(self):
        project = self.new_project("Diagrams")
        tid = project["coordinator"]["id"]
        (Path(project["project"]["workspace_path"]) / "chart.md").write_text(FENCE + "```")
        message = FENCE + "```\n\n[chart.md](./chart.md)"
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.execute(
                "INSERT INTO messages (id,thread_id,role,author_label,content,tool_calls_json,usage_json,status,created_at)"
                " VALUES ('msg_chart',?,'assistant','Assistant',?,'[]','{}','done','2026-12-05T10:00:00Z')",
                (tid, message),
            )
        await self.open(390, 844, mobile=True, thread=tid)
        await self.wait("q('.md-block[data-block-idx=\"0\"] > .md-mermaid svg')")
        await self.wait("q('.md-mermaid-viewport').scrollWidth > q('.md-mermaid-viewport').clientWidth"
                        " && document.documentElement.scrollWidth === innerWidth")
        await self.click('.md-mermaid [data-action="zoom"]', touch=True)
        await self.wait("q('.md-mermaid-stage svg').getBoundingClientRect().width <= innerWidth")
        await self.click('.md-mermaid-dialog [aria-label="Close"]', touch=True)
        await self.cdp.eval_js("document.querySelector('.md-block .block-reply-btn').click()")
        await self.wait("q('.composer-reply-excerpt').textContent.startsWith('flowchart LR')")
        await self.click('.composer-reply-cancel', touch=True)
        # Reopening identical Markdown in another host must use the cached SVG.
        await self.cdp.eval_js("""document.querySelector('iframe[srcdoc*="mermaid"]').contentWindow.mermaid.render =
            () => { throw Error('unexpected render'); }""")
        await self.click('.local-file-ref', touch=True)
        await self.wait("q('#fp-body .md-mermaid svg foreignObject')?.checkVisibility()")
        await self.click('#fp-body .md-mermaid-viewport', touch=True)
        await self.press("Escape", 27)
        await self.wait("!q('.md-mermaid-dialog') && q('#modal-file-preview').checkVisibility()")

    async def test_mermaid_errors_and_untrusted_labels(self):
        tid = self.new_project("Diagrams")["coordinator"]["id"]
        await self.open(thread=tid)
        invalid = "flowchart LR\n A[unfinished"
        payload = """flowchart LR
 A["<script>parent.diagramRan=1</script>safe"] --> B["<img src='missing' onerror='parent.diagramRan=2'>label"]
 click A "javascript:parent.diagramRan=3" _self"""
        await self.fill("#composer-input", f"```mermaid\n{invalid}\n```\n\n```Mermaid\n{payload}\n```")
        await self.click("#btn-composer-md")
        await self.click("#btn-composer-preview")
        await self.wait("q('.md-mermaid-error:not([hidden])') && q('.md-mermaid svg')")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('.md-mermaid pre').innerText.trimEnd()"), invalid)
        self.assertTrue(await self.cdp.eval_js("""(() => {
            const block = document.querySelector('.md-mermaid');
            const svg = document.querySelector('.md-mermaid svg');
            svg.querySelector('.node').dispatchEvent(new MouseEvent('click'));
            const frame = document.querySelector('iframe[srcdoc*="mermaid"]').contentDocument;
            return block.querySelector('.md-mermaid-error').checkVisibility() && !block.querySelector('svg')
                && !frame.querySelector('svg, [id^="ddiagram-"]')
                && !svg.querySelector('script, [onerror], [onclick], [href], img')
                && !window.diagramRan;
        })()"""))

    async def test_mermaid_note_preview_keeps_source_editable(self):
        project = self.new_project("Diagrams")
        notes = f"/api/projects/{project['project']['id']}/notes"
        text = "# Chart\n\n" + FENCE + "```\n"
        self.api(notes, "POST", {"slug": "chart", "content": text})
        await self.open(1680, 960, thread=project["coordinator"]["id"])
        await self.click("#btn-toggle-notes")
        await self.click('#notes-list [data-note-slug="chart"]')
        await self.wait("q('.note-live .cm-content') === document.activeElement")
        await self.cdp.eval_js("document.activeElement.blur()")
        await self.wait("q('.note-live .md-mermaid svg foreignObject')?.checkVisibility()")
        await self.click(".note-live .md-mermaid-viewport")
        await self.wait("q('.md-mermaid-stage svg')")
        await self.press("Escape", 27)
        await self.click('.note-live [data-action="toggle"]')
        await self.click(".note-live .md-mermaid pre")
        await self.wait("q('.note-live .cm-md-fence') && !q('.note-live .md-mermaid')")
        self.assertEqual(await self.cdp.eval_js("document.querySelector('.note-live').noteLive.getText()"), text)

    async def test_mermaid_load_retry(self):
        tid = self.new_project("Diagrams")["coordinator"]["id"]
        await self.open(thread=tid)
        await self.cdp.send("Network.setBlockedURLs", {"urls": ["*/vendor/mermaid/mermaid.min.js*"]})
        await self.fill("#composer-input", FENCE + "```")
        await self.click("#btn-composer-md")
        await self.click("#btn-composer-preview")
        await self.wait("q('.md-mermaid-error:not([hidden])')?.textContent === 'Could not load Mermaid.'")
        await self.cdp.send("Network.setBlockedURLs", {"urls": []})
        await self.click('.md-mermaid [data-action="toggle"]')
        await self.wait("q('.md-mermaid svg')?.checkVisibility() && q('.md-mermaid-error').hidden")
