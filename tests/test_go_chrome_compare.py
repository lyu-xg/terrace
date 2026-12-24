"""Synthetic CLI runs against the real Terrace HTTP, WS and Chrome UI."""

import base64
import json
import os
from pathlib import Path

from tests import go_chrome_harness as harness


class GoChromeCompareTest(harness.GoChromeTest):
    def configure_server_environment(self):
        (self.root / "agy-models.txt").write_text(
            "cedar-high   Cedar (High)\ncedar-low   Cedar (Low)\n"
            "maple-high   Maple (High)\nmaple-low   Maple (Low)\n"
        )
        # Keep the fixture Coordinator's response separate from the two plan-mode workers.
        (self.root / "fake-agy").write_text(harness.AGENT.replace(
            'reply = (fixture / "reply.md").read_text()',
            'reply = (fixture / (sys.argv[sys.argv.index("--model")+1] + ".md" '
            'if "--mode" in sys.argv else "reply.md")).read_text()',
        ))
        (self.root / "usage.json").write_text(json.dumps({
            "input_tokens": 1820, "output_tokens": 256, "cache_read_tokens": 450, "cost_usd": 0.024,
        }))
        (self.root / "cedar-low.md").write_text(
            "## Retry at the edge\n\nKeep the client simple. Retry a read once after a short delay.\n\n"
            "1. Set a deadline for each request.\n2. Add jitter to spread out retries.\n\n"
            "~~~js\nawait retry(fetchPage, 1)\n~~~\n\n"
            "**Trade-off**\n\nSlow requests may still fail during a long outage."
        )
        (self.root / "maple-high.md").write_text(
            "## Queue deferred work\n\nStore a job ID and let a worker retry the request in the background.\n\n"
            "- Return a receipt immediately.\n- Expire stale jobs after an hour.\n\n"
            "~~~js\nawait queue.add(job)\n~~~\n\n"
            "**Trade-off**\n\nClients need a [status page](https://example.org/status) to track progress."
        )
        self.set_reply("Both responses are ready for review.", hold=True)

    async def capture(self, theme):
        await self.choose_theme(theme, via_js=True)
        await self.cdp.eval_js("document.fonts.ready.then(() => new Promise(r => "
                               "requestAnimationFrame(() => requestAnimationFrame(() => r(true)))))")
        await self.cdp.eval_js("Promise.allSettled(document.getAnimations().filter(a => "
                               "a.effect.getTiming().iterations !== Infinity).map(a => a.finished)).then(() => true)")
        png = await self.cdp.send("Page.captureScreenshot", {"format": "png"})
        directory = Path(os.environ.get("TERRACE_COMPARE_SCREENSHOTS", "/tmp/terrace-compare-verify"))
        directory.mkdir(parents=True, exist_ok=True)
        (directory / f"compare-{theme}.png").write_bytes(base64.b64decode(png["data"]))

    async def test_blind_compare(self):
        repo = self.scan / "orchard"
        repo.mkdir()
        self.git(repo, "init", "-q", "-b", "main")
        self.git(repo, "-c", "user.name=Example", "-c", "user.email=test@example.test",
                 "commit", "--allow-empty", "-qm", "Initial version")
        self.api("/api/meta?refresh_models=1")
        p = self.api("/api/projects", "POST", {"name": "Orchard", "workspace_path": str(repo)})
        base = "/api/projects/" + p["project"]["id"]
        await self.open(1680, 980, thread=p["coordinator"]["id"])
        await self.click("#btn-new-thread")
        await self.click("#btn-compare")
        await self.wait("q('#compare-blind').checked && q('#compare-rows').children.length === 2")
        await self.fill("#compare-title", "Retry strategies")
        await self.fill("#compare-prompt", "Compare retry strategies for a public API. Give an example and a trade-off.")
        await self.click("#compare-add")
        await self.click("#compare-add")
        await self.wait("q('#compare-add').disabled && q('#compare-rows').children.length === 4")
        for _ in range(2):
            await self.click(".compare-row:last-child button")
        await self.wait("q('.compare-row button').disabled")
        selection = await self.cdp.eval_js("""[...document.querySelectorAll('.compare-row')].map((row,i) => {
          const model = row.querySelector('.compare-model');
          model.value = i ? 'maple-high' : 'cedar-high';
          model.dispatchEvent(new Event('change'));
          const effort = row.querySelector('.compare-effort');
          effort.value = i ? 'high' : 'low';
          return [model.value, effort.value];
        })""")
        self.assertEqual(selection, [["cedar-high", "low"], ["maple-high", "high"]])
        await self.click("#compare-form [type=submit]")
        await self.visible('.compare-pane [data-decision="cancel"]')
        await self.wait("q('#worker-list .compare-card .running') && !q('#worker-list .thread-item')")
        (self.root / "release").touch()
        await self.visible(".compare-column [data-winner]:enabled")
        await self.wait("q('.compare-output pre') && q('.compare-output a') && q('.compare-metrics').innerText.includes('$0.024')")
        await self.wait("q('#worker-list').children.length === 1 && q('#worker-list .compare-card .done')")
        await self.wait("q('#coordinator-pane').checkVisibility() && q('#worker-pane').checkVisibility()")
        await self.wait("""(() => {
          const [a,b] = [...document.querySelectorAll('.compare-column')].map(e => e.getBoundingClientRect());
          return Math.abs(a.right-b.left) < 1 && Math.abs(a.width-b.width) < 1 && b.right <= innerWidth + 1;
        })()""")
        await self.click(".compare-context summary")
        await self.wait("q('.compare-context details').innerText.includes('public API')")
        self.assertIn(self.git(repo, "rev-parse", "--short=8", "HEAD").strip(),
                      await self.cdp.eval_js("document.querySelector('.compare-context').innerText"))
        groups = self.api(base + "/comparisons")["comparisons"]
        self.assertEqual(len(groups), 1)
        group = groups[0]
        self.assertTrue(group["blind"])
        candidates = group["candidates"]
        self.assertEqual(len(candidates), 2)
        raw = self.api(base + "/threads")["threads"]
        for c in candidates:
            tid = c["thread_id"]
            detail = self.api("/api/threads/" + tid)
            row = next(t for t in raw if t["id"] == tid)
            for item in [row, detail["thread"], c, *detail["messages"]]:
                for key in ("model", "driver", "effort", "bridge_id"):
                    self.assertFalse(item.get(key))
                self.assertNotRegex(json.dumps(item), r"cedar-low|maple-high")
        await self.wait("q('.compare-pane').innerText.includes('Candidate A') && q('.compare-pane').innerText.includes('Candidate B')")
        self.assertNotRegex(await self.cdp.eval_js("document.body.innerText"), r"cedar-low|maple-high")
        await self.capture("light")
        await self.toggle_language()
        await self.wait("q('.compare-pane').innerText.includes('候选 A') && q('.compare-pane').innerText.includes('揭晓模型')")
        await self.toggle_language()
        await self.wait("q('.compare-pane').innerText.includes('Reveal models')")
        await self.click(".compare-column [data-inspect]")
        await self.wait("!q('.compare-pane') && q('#worker-pane .md-body')")
        self.assertNotRegex(await self.cdp.eval_js("document.querySelector('#worker-pane').innerText"), r"cedar-low|maple-high")
        await self.click("#btn-worker-threads")
        await self.wait("q('#worker-threads-list .active .thread-model-tag')?.textContent === ''")
        await self.click("#btn-worker-threads")
        await self.click(".compare-card")
        await self.visible(".compare-column [data-winner]")
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.visible(".compare-tabs")
        await self.click(".compare-tabs button:last-child", touch=True)
        await self.wait("q('.compare-column:last-child').getBoundingClientRect().left === 0")
        await self.wait("q('.compare-tabs button:last-child').getAttribute('aria-pressed') === 'true'")
        await self.cdp.set_viewport(1680, 980)
        await self.click('[data-decision="reveal"]')
        await self.wait("""['cedar-low · low','maple-high · high'].every(name =>
          q('.compare-pane').innerText.includes('agy · ' + name)) && q('.compare-column [data-winner]:enabled')""")
        await self.wait("q('#worker-list .compare-card').innerText.includes('Revealed')")
        for c in candidates:
            thread = self.api("/api/threads/" + c["thread_id"])["thread"]
            self.assertIn(thread["model"], ("cedar-low", "maple-high"))
        await self.capture("dark")
        await self.fill(".compare-note", "Clearer example")
        await self.click(".compare-column:first-child [data-winner]")
        await self.wait("q('.compare-pane').innerText.includes('Resolved') && q('#resolved-list .compare-card')")
        await self.wait("!q('#worker-list .compare-card') && !q('#resolved-list .thread-item')")
        result = self.api("/api/comparisons/" + group["comparison_id"])["comparison"]
        self.assertEqual(result["winner_candidate_id"], candidates[0]["candidate_id"])
        self.assertEqual(result["resolution_summary"], "Clearer example")
        self.assertTrue(all(t["status"] == "resolved" for t in self.api(base + "/threads")["threads"]
                            if t["role"] == "worker"))
        await self.click("[data-close-compare]")
        await self.wait("q('#worker-pane').hidden && !q('.compare-pane')")


    @harness.with_sso
    async def test_mobile_bridge_picker_and_cancel(self):
        self.api("/api/meta?refresh_models=1")
        p = self.new_project("Mobile")
        await self.open(390, 844, mobile=True, thread=p["coordinator"]["id"])
        # Supply only bridge discovery. Creating and cancelling still go through the local Go server.
        await self.cdp.eval_js("""(() => {
          const original = window.fetch;
          window.fetch = (url, options) => url === '/api/bridges' ? Promise.resolve(Response.json({bridges:[
            {id:'offline', name:'Offline', status:'offline'},
            {id:'studio', name:'Studio', status:'online', mode:'agent', capabilities:{drivers:[
              {name:'claude', logged_in:true, models:['fir'], efforts:['low','high']}
            ]}}
          ]})) : original(url, options);
        })()""")
        await self.open_phone_sidebar()
        await self.click("#btn-new-thread", touch=True)
        await self.click("#btn-compare", touch=True)
        await self.wait("q('.compare-bridge').options.length === 2 && !q('.compare-driver option[value=claude]')")
        await self.fill("#compare-prompt", "List the risks")
        await self.cdp.eval_js("""(() => {
          const b = document.querySelector('.compare-bridge');
          b.value = 'studio';
          b.dispatchEvent(new Event('change'));
        })()""")
        await self.wait("q('.compare-driver').value === 'claude' && q('.compare-model').value === 'fir' "
                        "&& q('.compare-effort option[value=high]')")
        await self.cdp.eval_js("""(() => {
          const b = document.querySelector('.compare-bridge');
          b.value = '';
          b.dispatchEvent(new Event('change'));
        })()""")
        await self.click("#compare-form [type=submit]", touch=True)
        await self.visible(".compare-tabs")
        await self.assert_swipe_layout(390, 844)
        await self.click('[data-decision="cancel"]', touch=True)
        await self.wait("q('.compare-pane').innerText.includes('Cancelled')")
        await self.click("[data-close-compare]", touch=True)
        await self.visible("#coordinator-pane")

    async def open_ready_comparison(self):
        self.api("/api/meta?refresh_models=1")
        p = self.new_project("Summary")
        base = "/api/projects/" + p["project"]["id"]
        (self.root / "release").touch()
        g = self.api(base + "/comparisons", "POST", {
            "prompt": "Assess both strategies", "blind": True,
            "candidates": [{"driver": "agy", "model": name} for name in ("cedar-low", "maple-high")],
        })["comparison"]
        await self.open(thread=p["coordinator"]["id"])
        await self.click("#worker-list .compare-card")
        await self.visible('[data-winner="none"]')
        return base, g

    async def test_external_reveal_preserves_note_selection(self):
        _, g = await self.open_ready_comparison()
        await self.fill(".compare-note", "Clearer example")
        await self.cdp.eval_js("document.querySelector('.compare-note').setSelectionRange(2, 6, 'backward')")
        # Reveal from another client so only comparison.updated refreshes the pane.
        self.request_url(self.base + "/api/comparisons/" + g["comparison_id"] + "/reveal", "POST", {},
                         headers={"Origin": self.base, "Sec-Fetch-Site": "same-origin"})
        await self.wait("q('.compare-pane').innerText.includes('cedar-low')")
        self.assertEqual(await self.cdp.eval_js("""(() => {
            const note = document.querySelector('.compare-note');
            return [document.activeElement === note, note.value, note.selectionStart, note.selectionEnd, note.selectionDirection];
        })()"""), [True, "Clearer example", 2, 6, "backward"])

    async def test_pick_none_without_reveal(self):
        (self.root / "cedar-low.md").write_text("<img src=x onerror=alert(1)>")
        base, g = await self.open_ready_comparison()
        await self.wait("q('.compare-pane').innerText.includes('<img src=x') && !q('.compare-pane img')")
        await self.click(".compare-pane .copy-code-btn")
        await self.wait("q('.compare-pane .copy-code-btn').textContent === 'Copied'")
        await self.click('[data-winner="none"]')
        await self.wait("q('.compare-pane').innerText.includes('No winner') && q('#resolved-list .compare-card')")
        await self.toggle_language()
        await self.wait("q('#resolved-open-title').textContent === 'Worker 对比'")
        result = self.api("/api/comparisons/" + g["comparison_id"])["comparison"]
        self.assertEqual(result["winner_candidate_id"], "none")
        self.assertFalse(result["revealed_at"])
        self.assertNotRegex(json.dumps(self.api(base + "/threads")), r"cedar-low|maple-high")


class GoChromePipelineTest(harness.GoChromeTest):
    def configure_server_environment(self):
        (self.root / "agy-models.txt").write_text(
            "gemini-3-pro   Gemini 3 Pro\nclaude-sonnet-4   Claude Sonnet 4\n"
        )
        agent = self.root / "fake-agy"
        source = agent.read_text()
        marker = 'if any((fixture / mode).exists()'
        agent.write_text(source.replace(marker, r"""
model = sys.argv[sys.argv.index("--model") + 1] if "--model" in sys.argv else "coordinator"
with (fixture / "turns").open("a") as calls:
    calls.write(model + "\n")
if model == "claude-sonnet-4":
    assert "--mode" in sys.argv and "plan" in sys.argv
    assert Path("fixed").is_file()
    head = subprocess.check_output(["git", "rev-parse", "HEAD"], text=True).strip()
    reply = json.dumps({"version": 1, "head_sha": head, "verdict": "pass", "findings": []})
elif model == "gemini-3-pro":
    name = "fixed" if Path("initial").exists() else "initial"
    if name == "fixed":
        assert "missing fix" in sys.argv[sys.argv.index("-p") + 1]
    Path(name).write_text(name)
    subprocess.run(["git", "add", name], check=True)
    subprocess.run(["git", "commit", "-qm", name], check=True)
    reply = "Committed " + name
else:
    raise AssertionError("Unexpected Coordinator turn")
print(json.dumps({"event": "result", "result": {"status": "SUCCESS", "response": reply}}), flush=True)
raise SystemExit(0)
""" + marker, 1))

    async def test_verified_pipeline(self):
        self.api("/api/fs/workspaces", "POST", {"path": "pipeline", "init_git": True})
        repo = self.scan / "pipeline"
        self.git(repo, "config", "user.name", "Fixture")
        self.git(repo, "config", "user.email", "fixture@example.invalid")
        baseline = self.git(repo, "rev-parse", "main")
        self.api("/api/meta?refresh_models=1")
        created = self.api("/api/projects", "POST", {
            "name": "Pipeline", "workspace_path": str(repo),
            "check_cmd": "test -f fixed || { echo missing fix; exit 1; }",
            "allow_pipeline_checks": True, "allow_cooperative_readonly_review": True,
        })
        base = "/api/projects/" + created["project"]["id"]
        peer = self.api(base + "/threads", "POST", {
            "workspace_mode": "worktree", "title": "Overlapping edit", "auto_start": False,
        })["thread"]
        edit = Path(peer["workdir"]) / "initial"
        edit.write_text("edit")
        task = self.request_url(self.base + base + "/tasks", "POST", {
            "title": "Verified task", "brief": "Make the change",
            "writer": {"driver": "agy", "model": "gemini-3-pro"},
            "reviewer": {"driver": "agy", "model": "claude-sonnet-4"},
        }, headers={"Sec-Fetch-Site": "same-origin", "Origin": self.base})["task"]
        await self.open(thread=created["coordinator"]["id"])
        await self.click("#btn-sidebar-tasks")
        await self.click('[data-task-action="start"]')
        await self.cdp.wait_for("document.querySelector('#project-tasks-list [data-task-action=resume]') !== null", timeout=45)
        blocked = self.api(base + "/tasks/" + task["id"])["task"]
        self.assertEqual(blocked["blocked_reason"], "overlap", blocked["attempts"])
        await self.click(".pipeline-task summary")
        await self.wait("q('#project-tasks-list').textContent.includes('Overlapping paths')")
        edit.unlink()
        await self.click('[data-task-action="resume"]')
        await self.wait("q('#project-tasks-list').textContent.includes('Ready to land')")
        final = self.api(base + "/tasks/" + task["id"])["task"]
        self.assertEqual(final["state"], "ready_to_land")
        self.assertEqual([a["stage"] for a in final["attempts"]], [
            "implement", "check_cmd", "fix", "check_cmd", "independent_review", "conflict_radar", "conflict_radar",
        ])
        self.assertEqual((self.root / "turns").read_text().splitlines(), [
            "gemini-3-pro", "gemini-3-pro", "claude-sonnet-4",
        ])
        self.assertEqual(self.git(repo, "rev-parse", "main"), baseline)
