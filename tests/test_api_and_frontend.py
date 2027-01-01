"""Frontend (HTML/CSS/JS) regression tests."""

from __future__ import annotations

import json
import plistlib
import re
import subprocess
import unittest
from html.entities import html5
from html.parser import HTMLParser
from pathlib import Path

from tests.app_bundle import app_bundle_path

APP_ROOT = Path(__file__).resolve().parent.parent
STATIC_ROOT = APP_ROOT / "static"


def frontend_assets(ext: str) -> list[Path]:
    """Read first-party assets in the order the page loads them."""
    index = (STATIC_ROOT / "index.html").read_text(encoding="utf-8")
    return [
        STATIC_ROOT / name
        for name in re.findall(rf'(?:src|href)="static/([^/"]+\.{ext})\?[^"]+"', index)
    ]


def frontend_scripts() -> list[Path]:
    """Scripts for the Node VM tests in page order, with the app modules bundled as app.js."""
    return [app_bundle_path() if path.name == "app.js" else path for path in frontend_assets("js")]


def frontend_source(ext: str) -> str:
    paths = frontend_scripts() if ext == "js" else frontend_assets(ext)
    return "\n".join(path.read_text(encoding="utf-8") for path in paths)


class TestFrontendStaticAndLogic(unittest.TestCase):
    def test_bridge_shared_workspace_selection(self):
        script = r"""
const fs = require("fs"), assert = require("assert");
const src = fs.readFileSync("./static/app/thread-modals.js", "utf8");
const shared = {dataset:{}}, worktree = {}, mode = {
  querySelector: selector => selector.includes("shared") ? shared : worktree,
  setCustomValidity(value) { this.error = value; }
};
const repo = {dataset:{git:"false"}};
const bridge = {mode:"runner", capabilities:{supports_git_sync:true}};
const nodes = {"tf-mode":mode, "tf-bridge":{value:"runner"}, "tf-repo":{selectedOptions:[repo]}};
const update = new Function("$","bridgeById","tr",
  src.slice(src.indexOf("function updateThreadRepoMode()"),src.indexOf("function openResolveModal(")) +
  "\nreturn updateThreadRepoMode;")(id => nodes[id], () => bridge, key => key);
update();
assert(shared.disabled && worktree.disabled && mode.error);
bridge.capabilities.supports_local_workspace = true;
update();
assert(!shared.disabled && worktree.disabled && !mode.error);
assert.strictEqual(mode.value, "shared");
repo.dataset.git = "true";
update();
assert(!shared.disabled && worktree.disabled && !mode.error);
assert.strictEqual(shared.textContent, "bridge.workspace");
assert.strictEqual(mode.value, "shared");
bridge.capabilities.supports_local_workspace = false;
update();
assert(shared.disabled && worktree.disabled && mode.error);
bridge.capabilities = {supports_local_workspace:true};
update();
assert(!shared.disabled && worktree.disabled && !mode.error);
assert.strictEqual(mode.value,"shared");
bridge.mode = "agent";
update();
assert(!shared.disabled && !worktree.disabled && !mode.error);
assert.strictEqual(shared.textContent, "thread.modeShared");
assert.strictEqual(mode.value, "worktree");
"""
        subprocess.run(["node", "-e", script], check=True, cwd=APP_ROOT)

    def test_global_instructions_settings(self):
        html = (STATIC_ROOT / "index.html").read_text(encoding="utf-8")
        general = html.split('id="settings-general"', 1)[1].split("</section>", 1)[0]
        panel = general.split('id="settings-theme"', 1)[1].split('id="voice-settings"', 1)[0]
        self.assertIn('<details id="global-instructions-panel" class="worktree-setup">', panel)
        self.assertIn('<form id="global-instructions-form" autocomplete="off">', panel)
        self.assertIn("<fieldset disabled>", panel)
        self.assertIn('id="global-instructions-status" aria-live="polite"', panel)
        textarea = panel.split('<textarea id="global-instructions-text"', 1)[1].split(">", 1)[0]
        for attr in ('rows="5"', 'maxlength="16000"', 'autocomplete="off"', 'data-1p-ignore',
                     'data-lpignore', 'data-bwignore', 'data-protonpass-ignore', 'data-form-type="other"'):
            self.assertIn(attr, textarea)
        script = r"""
const fs = require("fs"), assert = require("assert/strict");
const i18n = require("./static/i18n.js");
const src = fs.readFileSync("./static/app/terrace-settings.js", "utf8");
const wire = new Function("$", "apiJson", "tr",
  src.slice(src.indexOf("function label("), src.indexOf("function wireVoiceSettings(")) +
  "\nwireGlobalInstructions();");
(async () => {
  for (const lang of ["en", "zh"]) {
    i18n.setLang(lang);
    for (const key of ["title","help","label","save","loading","saving","saved","restricted","loadError","saveError"]) {
      assert.ok(i18n.MESSAGES[lang]["globalInstructions." + key]);
    }
    const nodes = {}, fields = {};
    const $ = id => nodes[id] ||= {dataset: {}};
    const form = $("global-instructions-form"), panel = $("global-instructions-panel");
    const text = $("global-instructions-text"), status = $("global-instructions-status");
    form.querySelector = () => fields;
    const calls = [];
    wire($, (url, opts) => new Promise((resolve, reject) => {
      assert.equal(url, "/api/settings/global-instructions");
      calls.push({resolve, reject, opts});
    }), i18n.t);
    const toggle = open => { panel.open = open; return panel.ontoggle(); };
    const stale = toggle(true);
    await toggle(false);
    const load = toggle(true);
    assert.ok(fields.disabled);
    calls[1].resolve({instructions: "current"});
    await load;
    calls[0].resolve({instructions: "stale"});
    await stale;
    assert.equal(text.value, "current");
    assert.equal(fields.disabled, false);
    const submit = () => form.onsubmit({preventDefault() {}});
    text.value = " new ";
    const save = submit();
    assert.ok(fields.disabled);
    assert.deepEqual(calls[2].opts, {method: "PUT", body: JSON.stringify({instructions: " new "})});
    calls[2].resolve({instructions: "new"});
    await save;
    assert.equal(text.value, "new");
    assert.equal(status.textContent, i18n.t("globalInstructions.saved"));
    text.oninput();
    assert.equal(status.textContent, "");
    const failed = submit();
    calls[3].reject({status: 500});
    await failed;
    assert.equal(fields.disabled, false);
    assert.equal(status.textContent, i18n.t("globalInstructions.saveError"));
    const closing = submit();
    await toggle(false);
    calls[4].resolve({instructions: "hidden"});
    await closing;
    assert.equal(text.value, "");
    assert.equal(status.textContent, "");
    assert.ok(fields.disabled);
    const reopen = toggle(true);
    calls[5].resolve({instructions: "loaded"});
    await reopen;
    const saving = submit();
    await toggle(false);
    await toggle(true);
    calls[6].resolve({instructions: "old save"});
    await Promise.resolve();
    assert.ok(fields.disabled);
    assert.equal(text.value, "");
    calls[7].resolve({instructions: "latest"});
    await saving;
    assert.equal(text.value, "latest");
    assert.equal(status.textContent, "");
    const forbidden = submit();
    calls[8].reject({status: 403});
    await forbidden;
    assert.ok(fields.disabled);
    assert.equal(status.textContent, i18n.t("globalInstructions.restricted"));
    await toggle(false);
    const denied = toggle(true);
    calls[9].reject({status: 403});
    await denied;
    assert.ok(fields.disabled);
    assert.equal(status.textContent, i18n.t("globalInstructions.restricted"));
  }
})().catch(err => { console.error(err); process.exit(1); });
"""
        subprocess.run(["node", "-e", script], check=True, cwd=APP_ROOT)

    def test_idle_compact_settings_and_pressure_banner(self):
        html = (STATIC_ROOT / "index.html").read_text(encoding="utf-8")
        form = html.split('id="idle-compact-form"', 1)[1].split("</fieldset>", 1)[0]
        self.assertIn('type="checkbox" name="window_enabled"', form)
        for name in ("window_start", "window_end"):
            self.assertIn(f'name="{name}" type="time"', form)
        for element in ("idle-compact-panel", "idle-compact-form", "idle-compact-status",
                        "context-pressure-banner", "context-pressure-compact", "context-pressure-dismiss"):
            self.assertEqual(html.count(f'id="{element}"'), 1)
        script = r"""
const fs = require("fs"), assert = require("assert/strict");
const i18n = require("./static/i18n.js");
const src = fs.readFileSync("./static/app/project-settings.js", "utf8");
assert.match(src, /function wireDiskPanel\(\)\s*\{\s*wireIdleCompact\(\)/);
const wire = new Function("$","apiJson","tr","state","MutationObserver","document","toast",
  src.slice(src.indexOf("function diskPolicyFromForm("),src.indexOf("function wireDiskPanel(")) +
  "\nreturn wireIdleCompact;");
const composer = fs.readFileSync("./static/app/composer.js","utf8");
const render = new Function("tr","isThreadRunning","getActiveThread","compactSession",
  composer.slice(composer.indexOf("const dismissedPressure"),composer.indexOf("function renderComposerQueue(")) +
  "\nreturn renderPressureBanner;");
const tick = () => new Promise(resolve => setImmediate(resolve));
(async () => {
  for (const lang of ["en","zh"]) {
    i18n.setLang(lang);
    const nodes = {};
    const $ = id => nodes[id] ||= {addEventListener(k,fn){this[k]=fn;},
      classList: {add(){this.hidden=true;},toggle(k,v){this.hidden=v;}}};
    const policy = {enabled:false,idle_minutes:12,min_ratio:.4,min_tokens:150000,cooldown_minutes:60};
    const form=$("idle-compact-form"), fields={}, panel=$("idle-compact-panel"), status=$("idle-compact-status");
    form.elements = Object.fromEntries(Object.keys(policy).map(name => [name, {
      name, type: name==="enabled"?"checkbox":"number", get valueAsNumber(){return Number(this.value);}
    }]));
    const toggle=$("toggle"), start=$("start"), end=$("end");
    Object.assign(form.elements,{window_enabled:toggle,window_start:start,window_end:end});
    form.querySelector = () => fields;
    form.querySelectorAll = () => Object.values(form.elements);
    const calls = [], bodies = [];
    async function api(url,opts={}) {
      assert.equal(url,"/api/settings/idle-compact");
      calls.push(opts.method || "GET");
      const saved = opts.body ? JSON.parse(opts.body) : policy;
      if (opts.body) bodies.push(saved);
      const result = {...saved};
      if (!result.window_start) { delete result.window_start; delete result.window_end; }
      return {policy:result, server_timezone:"CST (UTC+08:00)", outside_window:!!result.window_start};
    }
    wire($,api,i18n.t,{approvalDecisions:true},class {observe(){}},{},()=>{})();
    panel.open=true; panel.toggle(); await tick();
    assert.equal(fields.disabled,false);
    assert.equal(form.elements.min_ratio.value,40);
    assert.equal(status.textContent,lang==="en"?"Off":"已关闭");
    assert.equal(toggle.checked,false);
    assert.match($("idle-compact-window-hint").textContent,/CST \(UTC\+08:00\)/);
    for (const input of [start,end]) {
      assert.equal(input.disabled,true);
      assert.equal(input.required,false);
    }
    form.elements.enabled.checked=true;
    form.elements.min_ratio.value=55;
    form.submit({preventDefault(){}}); await tick();
    assert.deepEqual(calls,["GET","PUT"]);
    assert.equal(form.elements.min_ratio.value,55);
    assert.match(status.textContent,lang==="en"?/Last scan/:/上次扫描/);
    const unrestricted={...policy,enabled:true,min_ratio:.55,window_start:"",window_end:""};
    assert.deepEqual(bodies[0],unrestricted);
    toggle.checked=true; toggle.change();
    assert.deepEqual([start.value,end.value],["02:00","06:00"]);
    for (const input of [start,end]) {
      assert.equal(input.disabled,false);
      assert.equal(input.required,true);
    }
    end.value=start.value;
    form.submit({preventDefault(){}}); await tick();
    assert.equal(calls.length,2);
    assert.match(status.textContent,lang==="en"?/different start and end/:/不能相同/);
    start.value="23:30"; end.value="06:00";
    form.submit({preventDefault(){}}); await tick();
    assert.deepEqual(bodies[1],{...unrestricted,window_start:"23:30",window_end:"06:00"});
    assert.match(status.textContent,lang==="en"?/Outside window.*Last scan.*Last compact/:/不在执行时段内.*上次扫描.*上次压缩/);
    assert.match(status.textContent,/23:30–06:00.*CST \(UTC\+08:00\)/);
    toggle.checked=false; toggle.change();
    assert.ok(start.disabled && end.disabled && !start.required && !end.required);
    form.submit({preventDefault(){}}); await tick();
    assert.deepEqual(bodies[2],unrestricted);
    assert.deepEqual([start.value,end.value],["",""]);
    assert.doesNotMatch(status.textContent,/Outside window|不在执行时段内/);
    let thread={id:"a",status:"idle",context_tokens:780,context_pressure:{level:"recommend",ratio:.78}};
    const pane={el:$}, sent=[];
    const show=render(i18n.t,t=>t.is_running,()=>thread,(t,focus)=>sent.push([t.id,focus]));
    const banner=$("context-pressure-banner").classList;
    for (const patch of [{status:"running"},{is_running:true},{bridge_id:"b"},{worktree_cleaned:true},
                          {pending_request:{}},{context_tokens:0},{context_pressure:{level:"warn"}}]) {
      show(pane,{...thread,...patch},false); assert.equal(banner.hidden,true);
    }
    show(pane,thread,true); assert.equal(banner.hidden,true);
    show(pane,thread,false); assert.equal(banner.hidden,false);
    assert.match($("context-pressure-text").textContent,/78%/);
    $("context-pressure-dismiss").onclick();
    show(pane,thread,false); assert.equal(banner.hidden,true);
    thread={...thread,id:"b",context_pressure:{level:"critical",ratio:.91},context_tokens:910};
    show(pane,thread,false); assert.equal(banner.hidden,false);
    await $("context-pressure-compact").onclick();
    assert.deepEqual(sent,[["b",""]]);
    show(pane,{...thread,context_tokens:0},false); assert.equal(banner.hidden,true);
  }
})().catch(err=>{console.error(err);process.exitCode=1;});
"""
        subprocess.run(["node", "-e", script], check=True, cwd=APP_ROOT)

    def test_housekeeping_preview_policy_and_selection(self):
        script = r"""
const fs = require("fs"), assert = require("assert");
const i18n = require("./static/i18n.js");
const src = fs.readFileSync("./static/app/project-settings.js", "utf8");
const wire = new Function("$","apiJson","tr","MutationObserver","document","confirm",
    src.slice(src.indexOf("function wireHousekeeping()"), src.indexOf("function wireDiskPanel()")) +
    "\nreturn wireHousekeeping;");
const nodes = {};
function element() {
  return { addEventListener(name, fn) { this[name] = fn; }, querySelector: () => ({}),
    append() {}, replaceChildren() {}, elements: {auto:{}, cooldown_days:{}} };
}
const $ = id => nodes[id] ||= element();
const calls = [];
async function api(url, opts) {
  const body = JSON.parse(opts.body || "{}");
  calls.push([url, body]);
  if (url.endsWith("policy")) return {done_workers: body.done_workers || {auto:false,cooldown_days:7}};
  return { dry_run: !body.apply, eligible: 1, resolved: Number(!!body.apply),
    skipped_by_reason: {open_request:1}, workers: [
      {thread_id:"a",decision:"eligible",reason:"eligible",workspace:"shared"},
      {thread_id:"b",decision:"skipped",reason:"open_request",workspace:"shared"}] };
}
const tick = () => new Promise(resolve => setImmediate(resolve));
(async () => {
  for (const lang of ["en","zh"]) {
    i18n.setLang(lang);
    wire($,api,i18n.t,class {observe(){}},{createElement:element},()=>true)();
    const panel=$("housekeeping-panel"), form=$("housekeeping-form"), apply=$("housekeeping-apply");
    panel.open=true; panel.toggle(); await tick();
    assert.strictEqual(form.elements.auto.checked,false);
    assert.strictEqual(apply.textContent,lang==="en" ? "Resolve 1 eligible" : "归档符合条件的 1 个 Worker");
    form.elements.auto.checked=true; form.elements.cooldown_days.valueAsNumber=9;
    form.input(); assert(apply.disabled);
    form.submit({preventDefault(){}}); await tick();
    assert.deepStrictEqual(calls.at(-2)[1],{done_workers:{auto:true,cooldown_days:9}});
    apply.onclick(); await tick();
    assert.deepStrictEqual(calls.at(-1)[1],{apply:true,thread_ids:["a"]});
    assert(apply.disabled);
    assert($("housekeeping-summary").textContent.includes(lang==="en" ? "Open request" : "请求尚未处理完"));
  }
})().catch(err=>{ console.error(err);process.exitCode=1; });
"""
        subprocess.run(["node", "-e", script], check=True, cwd=APP_ROOT)

    def test_capabilities_runtime_inventory_is_coordinator_only(self):
        script = r"""
const fs = require("fs"), assert = require("assert");
const src = fs.readFileSync("./static/app/capabilities.js", "utf8");
function element(tag) {
  return { tag, children: [], append(node) { this.children.push(node); },
    replaceChildren() { this.children = []; }, setAttribute() {},
    get firstElementChild() { return this.children[0]; }, click() { this.onclick(); } };
}
const render = new Function("document", "tr", src.replace(/^(import|export) .*$/gm, "") +
  "\nreturn renderCapabilities;")({createElement: element}, key => key);
const panel = element("div");
render(panel, {drivers: [{id:"codex",label:"Codex",available:true,model_count:2}], skills: [], secret_guard: {mode: "block"}, mcp_tools: [
  {name: "list_worker_runtimes", role: "coordinator", description: "Cached models"},
  {name: "update_plan", role: "worker", description: "Plan"},
]});
const driverList = panel.children.flatMap(node => node.children).find(node => node.className === "cap-drivers");
assert.deepStrictEqual(driverList.children.map(row => row.firstElementChild.textContent), ["Codex"]);
const section = panel.children.at(-1);
const buttons = section.children.find(node => node.className === "cap-roles").children;
const names = () => section.children.at(-1).children.map(row => row.firstElementChild.textContent);
assert.deepStrictEqual(names(), ["list_worker_runtimes"]);
buttons[1].click();
assert.deepStrictEqual(names(), ["update_plan"]);
"""
        subprocess.run(["node", "-e", script], check=True, cwd=APP_ROOT)

    def test_capabilities_skips_empty_projects_and_aborts_stale_requests(self):
        script = r"""
const fs = require("fs"), assert = require("assert");
const src = fs.readFileSync("./static/app/capabilities.js", "utf8");
const state = {activeProjectId: null, projectPageOpen: true, projectPageTab: "capabilities"};
const calls = [], panel = {}, rendered = [];
const api = (url, opts) => new Promise((resolve, reject) => {
  calls.push({url, signal: opts?.signal, resolve, reject});
});
const refresh = new Function("state", "$", "tr", "apiJson", "renderCapabilities",
  src.replace(/^import .*$/gm, "").split("function renderCapabilities(")[0] +
  "\nreturn refreshCapabilities;"
)(state, () => panel, key => key, api, (_, data) => rendered.push(data));
(async () => {
  const empty = refresh();
  assert.strictEqual(calls.length, 0);
  await empty;
  state.activeProjectId = "proj_one";
  const first = refresh();
  const second = refresh(); // Same project, new language.
  assert.strictEqual(calls[0].url, "/api/capabilities?project_id=proj_one");
  assert(calls[0].signal.aborted);
  calls[0].resolve("late");
  await first;
  assert(!calls[1].signal.aborted);
  state.activeProjectId = "proj_two";
  const third = refresh();
  assert(calls[1].signal.aborted);
  calls[1].reject(new DOMException("Cancelled", "AbortError"));
  await second;
  calls[2].resolve("current");
  await third;
  assert.deepStrictEqual(rendered, ["current"]);
  const pending = refresh();
  state.activeProjectId = "";
  await refresh();
  assert.strictEqual(calls.length, 4);
  assert(calls[3].signal.aborted);
  calls[3].reject(new DOMException("Cancelled", "AbortError"));
  await pending;
  assert.deepStrictEqual(rendered, ["current"]);
})().catch(err => { console.error(err); process.exitCode = 1; });
"""
        subprocess.run(["node", "-e", script], check=True, cwd=APP_ROOT)

    def test_mermaid_frame_names_its_scripts_by_absolute_url(self) -> None:
        """Firefox cannot match 'self' or relative script URLs inside about:srcdoc, so both are explicit."""
        script = r"""
const assert = require("node:assert/strict");
const fs = require("node:fs");
const source = fs.readFileSync(process.argv[1], "utf8");
const start = source.indexOf("const MERMAID_SCRIPTS");
const end = source.indexOf("let mermaidLoader;");
assert.ok(start >= 0 && end > start);
const mermaidFrameSource = new Function(source.slice(start, end) + "; return mermaidFrameSource;")();
for (const [base, origin] of [
  ["https://terrace.example/", "https://terrace.example"],
  ["https://terrace.example/projects/", "https://terrace.example"],
  ["http://127.0.0.1:8000/laocan/#thread/t1", "http://127.0.0.1:8000"],
]) {
  const prefix = new URL("static/vendor/mermaid/", base).href;
  const html = mermaidFrameSource(base);
  assert.ok(html.includes(`script-src ${prefix}mermaid.min.js ${prefix}html-labels.min.js;`), html);
  assert.ok(html.includes(`<script src="${prefix}mermaid.min.js?v=13.0.0"></script>`), html);
  assert.ok(html.includes(`<script src="${prefix}html-labels.min.js?v=13.0.0"></script>`), html);
  assert.ok(prefix.startsWith(origin));
  assert.ok(!html.includes("'self'") && !/script-src[^;]*\?/.test(html), html);
  assert.ok(html.includes("default-src 'none'; script-src") && html.includes("style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'"));
}
// An opaque origin cannot be named in a CSP host-source, so fall back to 'self'.
assert.ok(mermaidFrameSource("file:///opt/terrace/index.html").includes("script-src 'self';"));
console.log("MERMAID_FRAME_OK");
"""
        res = subprocess.run(
            ["node", "-e", script, str(STATIC_ROOT / "app" / "mermaid.js")],
            capture_output=True, text=True, check=False,
        )
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertIn("MERMAID_FRAME_OK", res.stdout)

    def test_project_page_tab_order_and_initial_selection(self) -> None:
        html = (STATIC_ROOT / "index.html").read_text(encoding="utf-8")
        tabs = re.findall(r'<button\b[^>]*\bdata-pp-tab="[^"]+"[^>]*>', html)
        names = ["settings", "board", "memory", "library", "channels", "capabilities"]
        self.assertEqual(len(tabs), len(names))
        for button, name in zip(tabs, names):
            self.assertIn(f'data-pp-tab="{name}"', button)
            self.assertIn(f'aria-selected="{str(name == "settings").lower()}"', button)
        self.assertRegex(html, r'id="tab-project-settings" class="project-page-panel active"')
        self.assertEqual(html.count('class="project-page-panel active"'), 1)

    def test_notes_live_in_a_docked_pane_not_the_project_panel(self) -> None:
        html = (STATIC_ROOT / "index.html").read_text(encoding="utf-8")
        panel = html.split('<div id="project-page"', 1)[1].split("<!-- Modal:", 1)[0]
        self.assertNotIn("notes-layout", panel)
        self.assertNotIn('id="tab-notes"', html)
        pane = html.split('<aside id="notes-pane"', 1)[1].split("</aside>\n    <template", 1)[0]
        for needle in ('id="notes-layout"', 'id="notes-list"', 'id="notes-columns"', 'id="btn-close-notes-pane"'):
            self.assertIn(needle, pane)
        app = html.split('<div id="app" class="app-shell">', 1)[1].split('<div id="swipe-hint"', 1)[0]
        self.assertIn('<aside id="notes-pane"', app)
        self.assertIn('id="notes-splitter"', app)
        self.assertEqual(html.count('id="btn-toggle-notes"'), 1)
        self.assertIn('aria-keyshortcuts="Control+J Meta+J"', html.split('id="btn-toggle-notes"', 1)[1].split(">", 1)[0])
        js = frontend_source("js")
        self.assertIn('{ name: "notes", description: "slash.notes"', js)
        self.assertIn('plainShortcut && e.key.toLowerCase() === "j"', js)
        # The note list hides to a rail; Ctrl/⌘\\ toggles it and the rail has expand, new and find.
        rail = pane.split('id="notes-rail"', 1)[1].split("</div>", 1)[0]
        self.assertEqual(re.findall(r'<button id="([^"]+)"', rail), ["notes-list-expand", "notes-rail-new", "notes-rail-search"])
        for button in ("notes-list-expand", "notes-list-collapse"):
            self.assertIn('aria-keyshortcuts="Control+\\ Meta+\\"', html.split(f'id="{button}"', 1)[1].split(">", 1)[0])
        self.assertIn('plainShortcut && (e.key === "\\\\" || e.code === "Backslash")', js)

    def test_notes_live_list_prefix_and_continuation_decorations(self) -> None:
        """Exercise the editor's actual Markdown parser and decoration ranges without a DOM."""
        script = r"""
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { pathToFileURL } from "node:url";
const file = pathToFileURL(process.argv[1]);
const cm = new URL("../vendor/codemirror/codemirror.min.js", file);
const src = readFileSync(file, "utf8").replace("../vendor/codemirror/codemirror.min.js", cm.href)
  + "\nexport { EditorState, noteLanguage, buildDecorations };";
const { EditorState, noteLanguage, buildDecorations } =
  await import("data:text/javascript;base64," + Buffer.from(src).toString("base64"));

const doc = "- outer\n  1. [x] inner\n     continued\n     - deep\n\n  outer again\n\n~~~\n\n~~~\n\n- another\n\n  [ ] later";
const start = doc.indexOf("  1.");
const body = doc.indexOf("inner");
function inspect(anchor, head = anchor, focused = true) {
  const state = EditorState.create({ doc, selection: { anchor, head }, extensions: [noteLanguage.extension] });
  const lines = {}, boxes = [];
  buildDecorations(state, focused).between(0, doc.length, (from, to, deco) => {
    if (from === to) lines[state.doc.lineAt(from).number] = deco.spec;
    else assert.ok(!doc.slice(from, to).includes("\n"));
    if (deco.spec.widget) boxes.push(doc.slice(from, to));
  });
  assert.equal(state.doc.toString(), doc);
  return { lines, boxes };
}
const { lines, boxes } = inspect(body);
assert.deepEqual(boxes, ["- ", "[x] ", "- ", "- "]);
assert.match(lines[2].class, /cm-md-list-ordered cm-md-list-task/);
for (const [n, depth] of [[1, 0], [2, 1], [3, 1], [4, 2], [6, 0]])
  assert.ok(lines[n].attributes.style.includes("--list-depth: " + depth));
assert.match(lines[3].class, /cm-md-list-continuation/);
assert.match(lines[6].class, /cm-md-list-continuation/);
assert.equal(lines[7].class, "cm-md-blank");
assert.equal(lines[9].class, "cm-md-codeblock");
for (let pos = start; pos < body; pos++) assert.equal(inspect(pos).lines[2], undefined);
assert.equal(inspect(body + 2, body - 1).lines[2], undefined);
assert.deepEqual(inspect(body + 2, body).boxes, boxes);
assert.deepEqual(inspect(0, start).boxes, boxes.slice(1));
assert.deepEqual(inspect(start, body, false).boxes, boxes);
"""
        subprocess.run(["node", "--input-type=module", "-e", script, str(STATIC_ROOT / "app/note-editor.js")],
                       check=True)

    def test_notes_title_and_layout_helpers(self) -> None:
        """Note titles match the server rule, and a stored layout is sanitized before use."""
        script = r"""
const fs = require("fs");
const assert = require("assert");
const src = fs.readFileSync(process.argv[1], "utf8");
function extractFn(name) {
  const start = src.indexOf(`function ${name}(`);
  assert.notEqual(start, -1, `missing ${name}`);
  let depth = 0, i = src.indexOf("{", src.indexOf(")", start));
  for (; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}") { depth--; if (depth === 0) return src.slice(start, i + 1); }
  }
  throw new Error(`unterminated ${name}`);
}
const constants = src.match(/^  const NOTE_(?:MAX_OPEN|SLUG_RE) = [^\n]+;/gm);
assert.equal(constants.length, 2);
const stored = new Map();
const fns = new Function("readPreference", `
  ${constants.join("\n")}
  ${["noteLayoutKey", "readNoteLayout", "titleFromMarkdown"].map(extractFn).join("\n")}
  return { readNoteLayout, titleFromMarkdown, NOTE_MAX_OPEN };
`)((name) => stored.get(name) ?? null);

const titles = [
  ["# Plan\nbody", "Plan"],
  ["intro\n\n## Second ##\n", "Second"],
  ["```\n# not a title\n```\n### Real", "Real"],
  ["no heading", "fallback"],
  ["#hashtag only\n", "fallback"],
  ["   # Indented three spaces", "Indented three spaces"],
  ["# 周计划", "周计划"],
];
for (const [text, want] of titles) assert.equal(fns.titleFromMarkdown(text, "fallback"), want, text);

const empty = { open: [], active: null, mobileView: "list", listCollapsed: null };
assert.deepEqual(fns.readNoteLayout("proj_a"), empty);
stored.set("notes_layout_proj_a", "{not json");
assert.deepEqual(fns.readNoteLayout("proj_a"), empty);
const open = [
  { slug: "alpha", mode: "source", weight: 1.5 },
  { slug: "../escape", mode: "live", weight: 1 },
  { slug: "alpha", mode: "live", weight: 1 },
  { slug: "beta", mode: "bogus", weight: -4 },
  ...Array.from({ length: 10 }, (_, i) => ({ slug: `n${i}`, mode: "live", weight: 1 })),
];
stored.set("notes_layout_proj_a", JSON.stringify({ open, active: "../escape", mobileView: "note" }));
const layout = fns.readNoteLayout("proj_a");
assert.equal(layout.open.length, fns.NOTE_MAX_OPEN);
assert.deepEqual(layout.open.slice(0, 2), [
  { slug: "alpha", mode: "source", weight: 1.5 },
  { slug: "beta", mode: "live", weight: 1 },
]);
assert.equal(layout.active, "alpha");
assert.equal(layout.mobileView, "note");
// Only a real boolean counts as the user's choice to show or hide the note list.
assert.equal(layout.listCollapsed, null);
for (const [value, want] of [[true, true], [false, false], ["yes", null], [1, null]]) {
  stored.set("notes_layout_proj_a", JSON.stringify({ open: [], listCollapsed: value }));
  assert.equal(fns.readNoteLayout("proj_a").listCollapsed, want, String(value));
}
console.log("NOTES_HELPERS_OK");
"""
        res = subprocess.run(
            ["node", "-e", script, str(STATIC_ROOT / "app" / "notes.js")],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
        self.assertIn("NOTES_HELPERS_OK", res.stdout)

    def test_notes_save_races(self) -> None:
        """Autosave, reload, rename, delete and project-switch races in notes.js keep the user's text."""
        script = r"""
const fs = require("fs");
const assert = require("assert/strict");
const src = fs.readFileSync(process.argv[1], "utf8")
  .replace(/^import[\s\S]*?from "[^"]+";\n/gm, "")
  .replace(/^export \{[\s\S]*?\};\n?/m, "");

// A minimal element: any selector returns a stable child, so painting is observable.
function fakeEl() {
  const children = new Map();
  const classes = new Set();
  return {
    dataset: {}, textContent: "", title: "", value: "", innerHTML: "", disabled: false, children,
    classList: {
      toggle(name, on) { (on ?? !classes.has(name)) ? classes.add(name) : classes.delete(name); },
      add: (name) => classes.add(name), remove: (name) => classes.delete(name), contains: (name) => classes.has(name),
    },
    setAttribute() {}, focus() { fakeEl.focused.push(this); }, scrollIntoView() {}, setSelectionRange() {},
    querySelector(sel) {
      if (!children.has(sel)) children.set(sel, fakeEl());
      return children.get(sel);
    },
    querySelectorAll: () => [],
  };
}
fakeEl.focused = [];
function fakeColumns() {
  const cols = new Map();
  return {
    cols,
    add(slug) { const el = fakeEl(); el.dataset.noteSlug = slug; cols.set(slug, el); return el; },
    replaceChildren() { cols.clear(); },
    querySelectorAll: () => [],
    querySelector(sel) {
      const slug = sel.match(/data-note-slug="([^"]+)"/)?.[1];
      const col = slug && cols.get(slug);
      if (!col) return null;
      return sel.endsWith(".note-col-title") ? col.querySelector(".note-col-title") : col;
    },
  };
}

function harness() {
  const calls = [];
  const timers = new Map();
  let nextTimer = 1;
  const columns = fakeColumns();
  const extra = new Map();
  const deps = {
    state: { activeProjectId: null },
    $: (id) => (id === "notes-columns" ? columns : extra.get(id) ?? null), escHtml: String, i18n: null, tr: (key) => key, CLOSE_SVG: "",
    getThreadLookup: () => new Map(), renderMarkdown: () => "", toast: () => {},
    formatRelativeTime: () => "", readPreference: () => null, writePreference: () => {},
    bindMessageActions: () => {},
    apiJson(path, opts = {}) {
      if (!opts.method && /\/notes(\?|$)/.test(path)) return Promise.resolve({ notes: [] });
      return new Promise((resolve, reject) => calls.push({ path, opts, resolve, reject }));
    },
    setTimeout(fn) { const id = nextTimer++; timers.set(id, fn); return id; },
    clearTimeout(id) { timers.delete(id); },
    window: {}, document: { activeElement: null, body: { body: true } }, confirm: () => true, TextEncoder,
  };
  const names = Object.keys(deps);
  const api = new Function(...names, `${src}
    return { notesState, saveNote, flushNotes, switchNotesProject, handleNotesEvent, closeNoteColumn,
             deleteNote, renameNote, createNote };`)(...names.map((n) => deps[n]));
  const runTimers = () => { const fns = [...timers.values()]; timers.clear(); fns.forEach((fn) => fn()); };
  return { ...api, calls, runTimers, deps, columns, extra };
}
const settle = async () => { for (let i = 0; i < 10; i++) await new Promise((r) => setImmediate(r)); };
function addDoc(h, projectId, slug, fields = {}) {
  const doc = {
    projectId, slug, title: slug, version: "v1", content: "saved", draft: "saved", loaded: true, loading: false,
    saving: false, timer: null, conflict: null, error: "", ...fields,
  };
  h.notesState.projectId = projectId;
  h.notesState.docs.set(slug, doc);
  h.notesState.open.push({ slug, mode: "live", weight: 1 });
  return doc;
}
function paintedColumn(h, slug) {
  const el = h.columns.add(slug);
  el.querySelector(".note-col-state").textContent = "B state";
  el.querySelector(".note-col-title").textContent = "B title";
  el.querySelector(".note-conflict").classList.add("hidden");
  return el;
}
function assertUntouched(el, label) {
  assert.equal(el.querySelector(".note-col-state").textContent, "B state", label);
  assert.equal(el.querySelector(".note-col-title").textContent, "B title", label);
  assert.equal(el.querySelector(".note-conflict").classList.contains("hidden"), true, label);
  assert.equal(el.querySelector(".note-conflict-text").textContent, "", label);
}
const conflictError = (data) => Object.assign(new Error("conflict"), { status: 409, data: { conflict: true, ...data } });

(async () => {
  // 1. The keepalive budget counts JSON-escaped bytes: newlines double in size.
  {
    const h = harness();
    addDoc(h, "A", "big", { draft: "\n".repeat(40000) });   // 40 KB raw, about 80 KB as JSON
    addDoc(h, "A", "mid1", { draft: "x".repeat(40000) });
    addDoc(h, "A", "mid2", { draft: "y".repeat(40000) });
    addDoc(h, "A", "small", { draft: "hello" });
    h.flushNotes({ keepalive: true });
    const sent = Object.fromEntries(h.calls.map((c) => [c.path.split("/").pop(), c.opts]));
    assert.deepEqual(Object.fromEntries(Object.entries(sent).map(([k, o]) => [k, o.keepalive])),
      { big: false, mid1: true, mid2: false, small: true });
    const keptBytes = Object.values(sent).filter((o) => o.keepalive)
      .reduce((n, o) => n + new TextEncoder().encode(o.body).length, 0);
    assert.ok(keptBytes <= 64 * 1024, `keepalive bodies total ${keptBytes}`);
  }

  // 2. Text typed while a save is in flight is still saved after switching project.
  {
    const h = harness();
    const doc = addDoc(h, "A", "n", { draft: "edit" });
    h.saveNote(doc);
    doc.draft = "edit and more";
    h.switchNotesProject("B");
    h.calls[0].resolve({ note: { slug: "n", version: "v2", updated_at: "2026-12-09T00:00:00Z" } });
    await settle();
    h.runTimers();
    await settle();
    assert.equal(h.calls.length, 2);
    assert.equal(h.calls[1].path, "/api/projects/A/notes/n");
    assert.deepEqual(JSON.parse(h.calls[1].opts.body), { content: "edit and more", version: "v2", force: false });
  }

  // 3. A remote change that loads while the user types becomes a conflict, not lost typing.
  {
    const h = harness();
    const doc = addDoc(h, "A", "n");
    h.handleNotesEvent("notes.updated", { project_id: "A", slug: "n", version: "v2" });
    assert.equal(h.calls.length, 1);
    doc.draft = "saved and typed";
    h.calls[0].resolve({ note: { slug: "n", version: "v2", content: "remote" } });
    await settle();
    assert.equal(doc.draft, "saved and typed");
    assert.equal(doc.version, "v1");
    assert.equal(doc.conflict?.current?.content, "remote");
  }

  // 4. A rename that lands during a save moves the save to the new name, in either order.
  for (const wsFirst of [true, false]) {
    const h = harness();
    const doc = addDoc(h, "A", "a", { draft: "draft" });
    h.saveNote(doc);
    const rename = () => h.handleNotesEvent("notes.updated", { project_id: "A", slug: "b", old_slug: "a", version: "v1" });
    if (wsFirst) rename();
    h.calls[0].reject(conflictError({ deleted: true, current: null }));
    await settle();
    if (!wsFirst) {
      assert.equal(doc.conflict?.deleted, true);
      rename();
    }
    assert.equal(doc.conflict, null, `wsFirst=${wsFirst}`);
    assert.equal(h.notesState.docs.get("b"), doc);
    assert.deepEqual(h.notesState.open.map((c) => c.slug), ["b"]);
    h.runTimers();
    await settle();
    assert.equal(h.calls.at(-1).path, "/api/projects/A/notes/b", `wsFirst=${wsFirst}`);
    assert.equal(JSON.parse(h.calls.at(-1).opts.body).version, "v1");
  }

  // 5. A save response from the previous project does not touch the new project's list.
  {
    const h = harness();
    const doc = addDoc(h, "A", "n", { draft: "edit" });
    h.saveNote(doc);
    h.switchNotesProject("B");
    h.notesState.list = [{ slug: "n", title: "B's note", updated_at: "2026-01-01T00:00:00Z" }];
    h.calls[0].resolve({ note: { slug: "n", version: "v2", updated_at: "2026-12-09T00:00:00Z" } });
    await settle();
    assert.deepEqual(h.notesState.list, [{ slug: "n", title: "B's note", updated_at: "2026-01-01T00:00:00Z" }]);
  }

  // 6. Delete and close that finish after a project switch leave the new project's same-named note open.
  for (const action of ["delete", "close"]) {
    const h = harness();
    const doc = addDoc(h, "A", "n", { draft: action === "close" ? "unsaved" : "saved" });
    const pending = action === "delete" ? h.deleteNote(doc) : h.closeNoteColumn("n");
    h.switchNotesProject("B");
    const other = addDoc(h, "B", "n");
    if (action === "delete") h.calls[0].resolve({ ok: true });
    else h.calls[0].resolve({ note: { slug: "n", version: "v2", updated_at: "2026-12-09T00:00:00Z" } });
    await pending;
    await settle();
    assert.equal(h.notesState.docs.get("n"), other, action);
    assert.deepEqual(h.notesState.open.map((c) => c.slug), ["n"], action);
  }
  // 7. A background save and a 409 delete from project A never paint project B's same-named column.
  {
    const h = harness();
    const doc = addDoc(h, "A", "untitled", { draft: "edit" });
    h.saveNote(doc);
    doc.draft = "edit and more";
    h.switchNotesProject("B");
    addDoc(h, "B", "untitled");
    const column = paintedColumn(h, "untitled");
    h.calls[0].resolve({ note: { slug: "untitled", version: "v2", updated_at: "2026-12-09T00:00:00Z" } });
    await settle();
    h.runTimers();                       // A's follow-up save starts while B is shown
    await settle();
    assert.equal(h.calls[1].path, "/api/projects/A/notes/untitled");
    assertUntouched(column, "background save start");
    h.calls[1].resolve({ note: { slug: "untitled", version: "v3", updated_at: "2026-12-09T00:00:01Z" } });
    await settle();
    assertUntouched(column, "background save end");
  }
  {
    const h = harness();
    const doc = addDoc(h, "A", "untitled");
    const pending = h.deleteNote(doc);
    h.switchNotesProject("B");
    addDoc(h, "B", "untitled");
    const column = paintedColumn(h, "untitled");
    h.calls[0].reject(conflictError({ deleted: false, current: { slug: "untitled", version: "v9" } }));
    await pending;
    await settle();
    assert.equal(doc.conflict?.current?.version, "v9");
    assertUntouched(column, "409 delete");
  }

  // 8. A reload that finishes after a rename keeps the new name and fetches it again.
  {
    const h = harness();
    const doc = addDoc(h, "A", "a");
    h.columns.add("a");
    h.handleNotesEvent("notes.updated", { project_id: "A", slug: "a", version: "v2" });
    assert.equal(h.calls[0].path, "/api/projects/A/notes/a");
    h.handleNotesEvent("notes.updated", { project_id: "A", slug: "b", old_slug: "a", version: "v1" });
    h.calls[0].resolve({ note: { slug: "a", version: "v2", content: "remote" } });
    await settle();
    assert.equal(doc.slug, "b");
    assert.equal(h.notesState.docs.get("b"), doc);
    assert.equal(h.notesState.docs.has("a"), false);
    assert.equal(doc.version, "v1");
    assert.equal(h.calls[1].path, "/api/projects/A/notes/b");
    h.calls[1].resolve({ note: { slug: "b", version: "v2", content: "remote" } });
    await settle();
    assert.equal(doc.slug, "b");
    assert.equal(doc.version, "v2");
    assert.equal(doc.draft, "remote");
  }
  {
    // The 404 variant: the old name is gone, but the note lives on under the new one.
    const h = harness();
    const doc = addDoc(h, "A", "a");
    h.handleNotesEvent("notes.updated", { project_id: "A", slug: "a", version: "v2" });
    h.handleNotesEvent("notes.updated", { project_id: "A", slug: "b", old_slug: "a", version: "v1" });
    h.calls[0].reject(Object.assign(new Error("Note not found"), { status: 404 }));
    await settle();
    assert.equal(doc.slug, "b");
    assert.equal(doc.error, "");
    assert.deepEqual(h.notesState.open.map((c) => c.slug), ["b"]);
  }

  {
    // Typing during the first fetch survives a rename refetch: the original baseline is kept.
    const h = harness();
    const doc = addDoc(h, "A", "a");
    h.columns.add("a");
    h.handleNotesEvent("notes.updated", { project_id: "A", slug: "a", version: "v2" });
    doc.draft = "saved and typed";
    h.handleNotesEvent("notes.updated", { project_id: "A", slug: "b", old_slug: "a", version: "v2" });
    h.calls[0].resolve({ note: { slug: "a", version: "v2", content: "remote" } });
    await settle();
    assert.equal(h.calls[1].path, "/api/projects/A/notes/b");
    h.calls[1].resolve({ note: { slug: "b", version: "v2", content: "remote" } });
    await settle();
    assert.equal(doc.draft, "saved and typed");
    assert.equal(doc.version, "v1");
    assert.equal(doc.conflict?.current?.content, "remote");
  }
  {
    // A newer version announced during a fetch is fetched once that fetch ends.
    const h = harness();
    const doc = addDoc(h, "A", "a");
    h.handleNotesEvent("notes.updated", { project_id: "A", slug: "a", version: "v2" });
    h.handleNotesEvent("notes.updated", { project_id: "A", slug: "a", version: "v3" });
    assert.equal(h.calls.length, 1);
    h.calls[0].resolve({ note: { slug: "a", version: "v2", content: "two" } });
    await settle();
    assert.equal(doc.draft, "two");
    assert.equal(h.calls.length, 2);
    h.calls[1].resolve({ note: { slug: "a", version: "v3", content: "three" } });
    await settle();
    assert.equal(doc.draft, "three");
    assert.equal(doc.conflict, null);
  }

  // 9. A rename that finishes after switching A -> B -> A leaves the reloaded note alone.
  {
    const h = harness();
    const doc = addDoc(h, "A", "a");
    const pending = h.renameNote(doc, "renamed");
    assert.equal(h.calls[0].opts.method, "PATCH");
    h.switchNotesProject("B");
    h.switchNotesProject("A");
    const fresh = addDoc(h, "A", "a");
    h.calls[0].resolve({ note: { slug: "renamed", version: "v1", updated_at: "2026-12-09T00:00:00Z" } });
    assert.equal(await pending, true);
    await settle();
    assert.equal(h.notesState.docs.get("a"), fresh);
    assert.equal(h.notesState.docs.has("renamed"), false);
    assert.equal(doc.slug, "a");
  }

  // 10. The notes sit beside the chat: a create or close that finishes after the user
  // moved to the chat composer leaves focus there. In the notes, or nowhere, it may move.
  for (const where of ["composer", "notes", "nowhere"]) {
    const h = harness();
    const inPane = { inPane: true };
    h.extra.set("notes-pane", { hidden: false, contains: (el) => el === inPane });
    const active = { composer: { id: "composer-input" }, notes: inPane, nowhere: h.deps.document.body }[where];
    h.notesState.projectId = "A";
    const created = h.createNote();
    h.deps.document.activeElement = active;
    const col = h.columns.add("untitled");
    fakeEl.focused.length = 0;
    h.calls[0].resolve({ note: { slug: "untitled", title: "Untitled", version: "v1", content: "# Untitled\n\n" } });
    await created;
    await settle();
    assert.equal(fakeEl.focused.includes(col.querySelector("textarea.note-editor, .note-live .cm-content")), where !== "composer", `create from ${where}`);

    const h2 = harness();
    const newBtn = fakeEl();
    h2.extra.set("notes-pane", { hidden: false, contains: (el) => el === inPane });
    h2.extra.set("notes-new", newBtn);
    addDoc(h2, "A", "a", { draft: "edited" });
    const closing = h2.closeNoteColumn("a");
    h2.deps.document.activeElement = where === "nowhere" ? h2.deps.document.body : active;
    fakeEl.focused.length = 0;
    h2.calls[0].resolve({ note: { slug: "a", version: "v2", updated_at: "2026-12-09T00:00:00Z" } });
    await closing;
    assert.equal(h2.notesState.open.length, 0);
    assert.equal(fakeEl.focused.includes(newBtn), where !== "composer", `close from ${where}`);
  }
  {
    // Hidden notes never take focus.
    const h = harness();
    h.extra.set("notes-pane", { hidden: true, contains: () => true });
    h.notesState.projectId = "A";
    const created = h.createNote();
    const col = h.columns.add("untitled");
    fakeEl.focused.length = 0;
    h.calls[0].resolve({ note: { slug: "untitled", title: "Untitled", version: "v1", content: "" } });
    await created;
    assert.equal(fakeEl.focused.length, 0);
  }
  console.log("NOTES_RACES_OK");
})().catch((err) => { console.error(err); process.exit(1); });
"""
        res = subprocess.run(
            ["node", "-e", script, str(STATIC_ROOT / "app" / "notes.js")],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
        self.assertIn("NOTES_RACES_OK", res.stdout)

    def test_binding_plan_preview_is_tied_to_its_text_and_response(self) -> None:
        script = r"""
const assert = require("node:assert/strict");
global.window = global;
const nodes = new Map();
global.document = { getElementById(id) {
  if (!nodes.has(id)) nodes.set(id, {
    value: "", checked: false, classList: { toggle() {} },
    addEventListener(event, fn) { this[event] = fn; },
  });
  return nodes.get(id);
}};
require("./static/channel-plan.js");
const el = document.getElementById.bind(document);
let respond, viewing = true, calls = [];
const plan = global.createChannelPlan({
  tr: (key, args) => [key, args?.reason].filter(Boolean).join(" "),
  escHtml: String, hashText: () => 123, // Force a collision to check the exact-text comparison.
  threadName: () => "", projectName: () => "", viewingChannels: () => viewing,
  refreshProjectChannels: async () => {},
  apiJson: (url, opts) => { calls.push([url, JSON.parse(opts.body)]); return respond(); },
});
plan.wireEvents();
plan.setProject("demo");
const entry = { adapter_id: "mock", conversation_id: "first" };
const text = JSON.stringify({bindings: [entry]});
const report = {results: [{binding: entry, status: "would_create"}]};
const edit = (text) => { el("plan-text").value = text; el("plan-text").input(); };
const preview = () => el("plan-preview").click();
(async () => {
  edit(text);
  let release;
  respond = () => new Promise(resolve => { release = resolve; });
  const stale = preview();
  edit(text + " ");
  release(report);
  await stale;
  assert.equal(el("plan-apply").disabled, true);
  assert.equal(el("plan-results").innerHTML, "");
  respond = async () => report;
  await preview();
  assert.deepEqual(calls.at(-1), ["/api/channel-bindings/apply", {bindings: [entry], dry_run: true}]);
  assert.equal(el("plan-apply").disabled, false);
  const count = calls.length;
  el("plan-text").value = text; // A programmatic replacement, without an input event.
  await el("plan-apply").click();
  assert.equal(calls.length, count);
  edit(JSON.stringify({bindings: [entry], dry_run: false}));
  await preview();
  assert.equal(calls.length, count);
  assert.equal(el("plan-apply").disabled, true);
  for (const [status, message] of [[401, "plan.unauthorized"], [403, "plan.forbidden"]]) {
    edit(text);
    respond = async () => { throw Object.assign(new Error("denied"), {status}); };
    await preview();
    assert.equal(el("plan-message").textContent.split(" ")[0], message);
    assert.equal(el("plan-apply").disabled, true);
  }
  edit(text);
  respond = async () => ({results: []});
  await preview();
  assert.equal(el("plan-apply").disabled, true);
  respond = async () => { throw Object.assign(new Error("bad mode"), {status: 400,
    data: {results: [{binding: entry, status: "error", error: "bad mode"}]}}); };
  await preview();
  assert.match(el("plan-results").innerHTML, /bad mode/);
  assert.equal(el("plan-apply").disabled, true);
  respond = async () => ({results: [{binding: entry, status: "would_create", reset_session: true}]});
  await preview();
  assert.equal(el("plan-confirm").hidden, false);
  assert.equal(el("plan-apply").disabled, true);
  el("plan-ack").checked = true;
  el("plan-ack").change();
  assert.equal(el("plan-apply").disabled, false);
  respond = async () => { throw new TypeError("connection lost"); };
  await el("plan-apply").click();
  assert.equal(el("plan-message").textContent.split(" ")[0], "plan.unknown");
  assert.equal(el("plan-apply").disabled, true);
  el("plan-file").files = [{arrayBuffer: async () => Uint8Array.of(0xff).buffer}];
  await el("plan-file").change();
  assert.equal(el("plan-message").textContent.split(" ")[0], "plan.readError");
  assert.equal(el("plan-apply").disabled, true);
  edit(text);
  respond = async () => report;
  await preview();
  respond = () => new Promise(resolve => { release = resolve; });
  const applying = el("plan-apply").click();
  viewing = false;
  release({results: [{binding: entry, status: "created"}]});
  await applying;
  viewing = true;
  plan.setProject("demo");
  assert.match(el("plan-results").innerHTML, /data-status="created"/);
  assert.equal(el("plan-apply").disabled, true);
})().catch(err => { console.error(err); process.exitCode = 1; });
"""
        subprocess.run(["node", "-e", script], cwd=APP_ROOT, check=True)


    def test_peer_preview_clamps_text_without_wrapping_the_exchange_header(self) -> None:
        css = frontend_source("css")
        preview = css.split(".event-fold-preview {", 1)[1].split("}", 1)[0]
        for rule in ("white-space: nowrap;", "overflow: hidden;", "text-overflow: ellipsis;"):
            self.assertIn(rule, preview)
        meta = css.split(".peer-meta {", 1)[1].split("}", 1)[0]
        self.assertIn("flex-wrap: nowrap;", meta)

    def test_peer_exchange_cards_real_project_colors_quiet_jump_and_safe_dom(self) -> None:
        css = frontend_source("css")
        msg_js = (STATIC_ROOT / "app" / "message-element.js").read_text(encoding="utf-8")
        blocks_js = (STATIC_ROOT / "app" / "message-blocks.js").read_text(encoding="utf-8")
        proj_js = (STATIC_ROOT / "app" / "projects.js").read_text(encoding="utf-8")

        # 1. Counterpart project color resolution reuses projects.js (16 presets + custom hex + auto/deleted fallback).
        script = r"""
const fs = require("fs");
const assert = require("assert");
const projSrc = fs.readFileSync(process.argv[1], "utf8");
const msgSrc = fs.readFileSync(process.argv[2], "utf8");
function extractFn(src, name) {
  const start = src.indexOf(`function ${name}(`);
  assert.notEqual(start, -1, `missing ${name}`);
  let depth = 0, i = src.indexOf("{", src.indexOf(")", start));
  for (; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}") { depth--; if (depth === 0) return src.slice(start, i + 1); }
  }
  throw new Error(`unterminated ${name}`);
}
const presetsBlock = projSrc.slice(
  projSrc.indexOf("  const PROJECT_COLOR_PRESETS = ["),
  projSrc.indexOf("  const PROJECT_COLORS_STORAGE_KEY")
);
const msgConsts = msgSrc.match(/^  const PEER_(?:OUTBOUND|INBOUND|FORWARD|JUMP)_SVG = [^\n]+;/gm);
assert.equal(msgConsts.length, 4);

const fns = new Function(`
  const state = { projects: [] };
  const pendingProjectColors = new Map();
  const readStoredProjectColors = () => ({});
  ${presetsBlock}
  ${["normalizeProjectColor", "hashProjectColor", "resolveProjectColor", "effectiveProjectForColor", "resolveDisplayProjectColor"].map(n => extractFn(projSrc, n)).join("\n")}
  ${msgConsts.join("\n")}
  ${["peerCounterpartProjectId", "peerColorSeed", "resolvePeerProjectColor", "peerDirectionSvg"].map(n => extractFn(msgSrc, n)).join("\n")}
  return {
    hashProjectColor, resolveDisplayProjectColor,
    peerCounterpartProjectId, peerColorSeed, resolvePeerProjectColor, peerDirectionSvg,
    PEER_JUMP_SVG,
  };
`)();

const projects = [
  { id: "proj_preset", name: "Release", theme_color: "blue" },
  { id: "proj_extended", name: "Security", theme_color: "crimson" },
  { id: "proj_custom", name: "Docs", theme_color: "#2a7f62" },
  { id: "proj_auto", name: "Ops", theme_color: "" },
];

// Explicit original preset, extended preset (data-accent-pair), custom hex, and Auto hash match sidebar color 1-to-1.
assert.equal(fns.resolvePeerProjectColor({ role: "peer_reply", peer: { project_id: "proj_preset" } }, projects), "blue");
assert.equal(fns.resolvePeerProjectColor({ role: "peer_sent", peer: { project_id: "proj_extended" } }, projects), "crimson");
assert.equal(fns.resolvePeerProjectColor({ role: "peer_request", peer: { project_id: "proj_custom" } }, projects), "#2a7f62");
assert.equal(
  fns.resolvePeerProjectColor({ role: "peer_notify", peer: { project_id: "proj_auto" } }, projects),
  fns.resolveDisplayProjectColor(projects[3])
);

// Forwarded peer_request resolves the forwarded destination project's real color.
assert.equal(
  fns.resolvePeerProjectColor({
    role: "peer_request",
    author_label: "Planning",
    peer: {
      project_id: "proj_preset",
      state: "forwarded",
      hops: [{ recipient_project_id: "proj_custom", to: "Docs/review" }],
    },
  }, projects),
  "#2a7f62"
);

// Deleted / unknown counterpart falls back deterministically via hashProjectColor.
const deletedColor = fns.resolvePeerProjectColor(
  { role: "peer_reply", author_label: "Retired", peer: { project_id: "proj_deleted", from: "Retired" } },
  projects
);
assert.equal(deletedColor, fns.hashProjectColor("proj_deleted"));
assert.equal(
  fns.resolvePeerProjectColor({ role: "peer_request", author_label: "Fallback", peer: { from: "External" } }, projects),
  fns.hashProjectColor("External")
);
assert.equal(fns.resolvePeerProjectColor({ role: "peer_reply", peer: {} }, projects), "stone");

// Untrusted XSS-like seeds never escape or throw; all SVGs are static inline markup.
const xssColor = fns.resolvePeerProjectColor(
  { role: "peer_reply", author_label: '<img src=x onerror="alert(1)">', peer: { project_id: '<svg onload=1>' } },
  projects
);
assert.match(xssColor, /^(?:pine|blue|indigo|violet|rose|amber|teal|stone)$/);
for (const [role, forwarded] of [
  ["peer_sent", false],
  ["peer_reply", false],
  ["peer_request", false],
  ["peer_request", true],
  ["peer_notify", false],
  ["peer_audit", false],
]) {
  const svg = fns.peerDirectionSvg(role, forwarded);
  assert.match(svg, /^<svg class="ico peer-dir-ico" viewBox="0 0 16 16" aria-hidden="true"><path d="[^"]+"\/><\/svg>$/);
}
assert.match(fns.PEER_JUMP_SVG, /^<svg class="ico peer-jump-ico" viewBox="0 0 16 16" aria-hidden="true"><path d="[^"]+"\/><\/svg>$/);
"""
        subprocess.run(
            ["node", "-e", script, str(STATIC_ROOT / "app" / "projects.js"), str(STATIC_ROOT / "app" / "message-element.js")],
            cwd=APP_ROOT,
            check=True,
        )

        # 2. Unified .event-fold.peer-fold markup, safe DOM, quiet jump icon preventing toggle, zero inline fold read action, zero emoji.
        peer_helpers = msg_js.split("  const PEER_OUTBOUND_SVG =", 1)[1].split("  function hasPendingImages(", 1)[0]
        peer_fn = msg_js.split("  function renderPeerMessage(", 1)[1].split("  function renderMessageElement(", 1)[0]
        for snippet in (peer_helpers, peer_fn):
            self.assertIsNone(
                re.search(r"[\U0001F300-\U0001FAFF\u2600-\u27BF\u2190-\u21FF]", snippet),
                "peer markup should use inline SVG icons rather than static emoji or unicode arrows",
            )
        self.assertIn('fold.className = "event-fold peer-fold"', peer_fn)
        self.assertIn('bar.className = "peer-audit-bar peer-meta"', peer_fn)
        self.assertIn('wrap.classList.add("is-peer")', peer_fn)
        self.assertIn('wrap.classList.add("is-peer-outbound")', peer_fn)
        self.assertIn('wrap.classList.add("is-peer-inbound")', peer_fn)
        self.assertIn('wrap.classList.add("is-peer-audit")', peer_fn)
        self.assertIn("setProjectColor(wrap, resolvePeerProjectColor(m))", peer_fn)
        self.assertIn('jumpLink.className = "peer-exchange-link"', peer_fn)
        self.assertNotIn("inline-open-btn", peer_fn)
        self.assertIn('jumpLink.setAttribute("aria-label", openLabel)', peer_fn)
        self.assertIn("jumpLink.title = openLabel", peer_fn)
        self.assertIn("jumpLink.innerHTML = PEER_JUMP_SVG", peer_fn)
        self.assertIn("e.preventDefault();", peer_fn)
        self.assertIn("e.stopPropagation();", peer_fn)
        self.assertNotIn("author.innerHTML", peer_fn)
        self.assertNotIn("note.innerHTML", peer_fn)
        self.assertIn("syncPeerCardColors();", proj_js)
        # No inline "Mark unread from here" button inside any event-fold body (normal hover menu still retains it).
        self.assertNotIn("appendMessageReadAction", msg_js)
        self.assertNotIn("appendMessageReadAction", blocks_js)
        self.assertIn("block-more-item mark-unread-btn msg-read-action", blocks_js)

        # 3. CSS derives peer tokens from real --project-accent / --dot-color; unified event-fold bar & borderless assistant prose.
        peer_vars = css.split(".msg-wrap.is-peer {", 1)[1].split("}", 1)[0]
        for decl in (
            "--peer-accent: var(--project-accent);",
            "--peer-dot: var(--dot-color, var(--peer-accent));",
        ):
            self.assertIn(decl, peer_vars)
        fold_rule = css.split(".msg-wrap.is-peer .peer-fold,\n.msg-wrap.is-peer .peer-audit-bar {", 1)[1].split("}", 1)[0]
        for decl in (
            "border: 1px solid var(--peer-card-border);",
            "border-inline-start: 3px solid var(--peer-accent);",
            "border-radius: var(--radius-lg);",
        ):
            self.assertIn(decl, fold_rule)
        external_rule = css.split(".msg-wrap.is-peer .peer-fold.is-peer-external,\n.msg-wrap.is-peer .peer-audit-bar.is-peer-external {", 1)[1].split("}", 1)[0]
        self.assertIn("border-inline-start-style: dashed;", external_rule)
        self.assertIn('[data-theme="dark"] .msg-wrap.is-peer {', css)
        jump_rule = css.split(".peer-meta .peer-exchange-link {", 1)[1].split("}", 1)[0]
        self.assertIn("border: 0;", jump_rule)
        self.assertIn("background: transparent;", jump_rule)
        peer_bubble = css.split(".msg-wrap.is-peer .msg-bubble {", 1)[1].split("}", 1)[0]
        self.assertIn("font-size: var(--fs-peer);", peer_bubble)
        self.assertIn("line-height: 1.6;", peer_bubble)
        dot_rule = css.split(".peer-project-dot {", 1)[1].split("}", 1)[0]
        self.assertIn("width: 7px;", dot_rule)
        self.assertIn("height: 7px;", dot_rule)
        self.assertIn("background: var(--peer-dot);", dot_rule)
        assistant_bubble = css.split(".msg-wrap.role-assistant .msg-bubble {", 1)[1].split("}", 1)[0]
        self.assertNotIn("border:", assistant_bubble)
        self.assertNotIn("background:", assistant_bubble)

    def test_search_jump_guards_auto_load_and_tracks_target_alignment(self) -> None:
        nav_js = (STATIC_ROOT / "app" / "navigation.js").read_text(encoding="utf-8")
        tl_js = (STATIC_ROOT / "app" / "timeline.js").read_text(encoding="utf-8")
        comp_js = (STATIC_ROOT / "app" / "composer.js").read_text(encoding="utf-8")
        send_js = (STATIC_ROOT / "app" / "send.js").read_text(encoding="utf-8")
        msg_js = (STATIC_ROOT / "app" / "message-element.js").read_text(encoding="utf-8")
        css = frontend_source("css")
        i18n_js = (STATIC_ROOT / "i18n.js").read_text(encoding="utf-8")

        self.assertIn("pending: true, pinToTarget: false, aborted: false", nav_js)
        self.assertIn("if (search && switched) alignSearchMessage(pane, pane.el(\"messages-container\"));", nav_js)
        self.assertIn("if (search && !search.aborted) search.earlier = res.earlier_messages || [];", nav_js)
        self.assertIn("if (!search.aborted)", nav_js)
        self.assertIn("focusSearchMessage(pane, search, { instant: switched })", nav_js)
        self.assertIn('pane.messageJumpKind = "search"', nav_js)
        self.assertIn("pane.stickToBottom = messageBottomGap(box) <= 1;", nav_js)
        self.assertIn("const wasPinned = Boolean(search.pinToTarget);", nav_js)
        self.assertIn("pane.messageSearch?.threadId === threadId && (pane.messageSearch.pending || pane.messageSearch.pinToTarget)", tl_js)
        self.assertIn("function releaseSearchFocus(pane, { abort = true } = {})", tl_js)
        self.assertIn('if (kind === "search") {', tl_js)
        self.assertIn("alignSearchMessage(pane, box)", tl_js)
        self.assertIn("pane.stickToBottom = messageBottomGap(box) <= 1;", tl_js)
        jump_bottom_fn = tl_js.split("function jumpToMessageBottom(", 1)[1].split("function captureConversationPosition(", 1)[0]
        self.assertIn("releaseSearchFocus(pane, { abort: true });", jump_bottom_fn)
        load_older_fn = tl_js.split("async function loadOlderMessages(", 1)[1].split("function handleMessageScroll(", 1)[0]
        self.assertLess(
            load_older_fn.index("releaseSearchFocus(pane, { abort: true });"),
            load_older_fn.index("if (!state.loadedThreads.has(threadId))"),
            "manual Load earlier must abort pending search focus even before the thread finishes loading",
        )
        patch_fn = tl_js.split("function patchMessageDom(", 1)[1].split("\nexport {", 1)[0]
        self.assertIn("const finishPatch = () => {", patch_fn)
        self.assertEqual(
            patch_fn.count("restoreConversationPosition("),
            1,
            "all patchMessageDom branches must share finishPatch() so early returns release bottom pinToTarget",
        )
        self.assertGreaterEqual(patch_fn.count("finishPatch();"), 5)
        self.assertIn("(appendedNodes.length > 0 || didTailPatch)", tl_js)
        self.assertIn("releaseSearchFocus(pane, { abort: true });", comp_js)
        self.assertIn("releaseSearchFocus(pane, { abort: true });", send_js)
        self.assertIn("releaseSearchFocus(pane, { abort: true });", msg_js)
        self.assertNotIn(".peer-toggle", css)
        self.assertNotIn("msg.expandPeer", i18n_js)
        self.assertNotIn("msg.collapsePeer", i18n_js)

    def test_unread_divider_pill_styles_prevent_wrapping(self) -> None:
        css = frontend_source("css")
        pill = css.split(".unread-divider-pill {", 1)[1].split("}", 1)[0]
        self.assertIn("white-space: nowrap;", pill)
        self.assertRegex(pill, r"\b(?:flex: 0 0 auto|flex-shrink: 0);")
        self.assertNotRegex(pill, r"\boverflow-wrap:\s*anywhere;")

    def test_unread_divider_dismiss_has_an_explicit_hit_box_and_svg(self) -> None:
        css = frontend_source("css")
        button = css.split(".unread-divider-pill button {", 1)[1].split("}", 1)[0]
        for declaration in ("width: 22px;", "height: 22px;", "flex: 0 0 22px;",
                            "margin: 0;", "align-items: center;", "justify-content: center;"):
            self.assertIn(declaration, button)
        js = frontend_source("js")
        divider = js.split("  function buildUnreadDivider(", 1)[1].split("  function dismissReadDivider(", 1)[0]
        self.assertIn('aria-label="${escHtml(tr("read.dismiss"))}">${CLOSE_SVG}</button>', divider)

    def test_thread_reference_pill_styles_keep_the_label_on_one_line(self) -> None:
        css = frontend_source("css")
        link = css.split(".md-body .thread-ref-link {", 1)[1].split("}", 1)[0]
        dot = css.split(".thread-ref-link .status-dot {", 1)[1].split("}", 1)[0]
        label = css.split(".thread-ref-label {", 1)[1].split("}", 1)[0]
        arrow = css.split(".thread-ref-arrow {", 1)[1].split("}", 1)[0]
        for declaration in ("display: inline;", "vertical-align: baseline;", "white-space: normal;",
                            "overflow-wrap: anywhere;", "line-height: inherit;", "box-decoration-break: clone;"):
            self.assertIn(declaration, link)
        self.assertNotIn("inline-flex", link)
        self.assertNotIn("white-space: nowrap;", link)
        self.assertNotIn("vertical-align: -", link)
        for declaration in ("display: inline-block;", "vertical-align: 0.14em;"):
            self.assertIn(declaration, dot)
        for declaration in ("display: inline;", "white-space: normal;",
                            "overflow: visible;", "text-overflow: clip;"):
            self.assertIn(declaration, label)
        self.assertIn("display: inline;", arrow)

    def test_project_approval_mode_controls_are_labelled(self) -> None:
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        css = frontend_source("css")
        self.assertNotIn('id="pf-approvals"', html)
        self.assertNotIn('id="pf-repositories"', html)
        self.assertNotIn('id="pf-id"', html)
        self.assertNotIn('id="btn-delete-project"', html)
        settings_tab = html.split('<div id="tab-project-settings"', 1)[1].split("</form>", 1)[0]
        pp_field = settings_tab.split('<div id="pp-approval-mode-field"', 1)[1].split('<label class="project-pin-setting">', 1)[0]
        pp_select = pp_field.split('<select id="pp-approval-mode"', 1)[1].split("</select>", 1)[0]
        self.assertIn('<label for="pp-approval-mode" data-i18n="approval.mode">', pp_field)
        self.assertIn('aria-describedby="pp-approval-mode-help"', pp_select)
        self.assertIn('id="pp-approval-mode-help"', pp_field)
        self.assertIn('id="btn-pp-approval-apply-all"', pp_field)
        self.assertIn('data-i18n="approval.applyAll"', pp_field)
        self.assertEqual(re.findall(r'<option value="([^"]+)"', pp_select), ["standard", "auto_local", "auto_all"])
        pp_approvals = settings_tab.split('<details id="pp-approvals"', 1)[1].split("</details>", 1)[0]
        self.assertIn('data-i18n="approval.settings"', pp_approvals)
        self.assertIn('id="pp-approval-sso-note"', pp_approvals)
        self.assertIn('id="pp-approval-rule-list"', pp_approvals)
        self.assertIn('id="pp-approval-create-custom"', pp_approvals)
        self.assertIn("#pp-approval-rule-list, #pp-approval-sso-note { margin-top: 10px; }", css)
        self.assertIn('aria-labelledby="project-switcher-caption project-switcher-name project-approval-mode-pill"', html)

    def test_approval_card_readability_css_and_i18n(self) -> None:
        css = frontend_source("css")
        target_code = css.split(".approval-target-code {", 1)[1].split("}", 1)[0]
        for declaration in (
            "max-height: 112px;",
            "overflow-y: auto;",
            "background: var(--bg-code);",
            "font-size: 12px;",
            "white-space: pre-wrap;",
            "overflow-wrap: anywhere;",
        ):
            self.assertIn(declaration, target_code)
        alt_text = css.split(".approval-alternative-text {", 1)[1].split("}", 1)[0]
        self.assertIn("font-size: 12.5px;", alt_text)
        self.assertIn("color: var(--text-secondary);", alt_text)
        self.assertIn(".approval-card-fold[open] .approval-fold-chevron", css)
        i18n_src = (APP_ROOT / "static" / "i18n.js").read_text(encoding="utf-8")
        for needle in (
            '"approval.details": "Details"',
            '"approval.details": "详情"',
            '"approval.byPolicy": "Project policy applied"',
            '"approval.byPolicy": "已应用项目策略"',
        ):
            self.assertIn(needle, i18n_src)

    def test_stale_approval_decisions(self) -> None:
        self.run_frontend_node(r"""
state.approvalDecisions = true;
sandbox.CSS = { escape: id => id };
const bodies = [];
let reason = "newer_user_message";
sandbox.fetch = async (url, opts) => {
  const body = JSON.parse(opts.body);
  bodies.push(body);
  if (body.decision === "denied" || (reason === "newer_user_message" && body.acknowledge_stale)) {
    return { ok: true, json: async () => ({ approval: { ...approval, decision: body.decision } }) };
  }
  return { ok: false, status: 409, json: async () => ({ code: "approval_stale", reason }) };
};
const control = (decision, ack = false) => ({
  dataset: { decision }, hasAttribute: () => ack, matches: () => false,
  classList: { toggle(key, value) { this[key] = value; } },
});
const cards = ["thread", "tasks"].map(() => ({
  warning: control(), buttons: [control("approved"), control("denied"), control("approved", true)],
  querySelector() { return this.warning; }, querySelectorAll() { return this.buttons; },
}));
sandbox.document.querySelectorAll = () => cards;
let approval = { id: "req_message", thread_id: "thr_review" };
const send = win.helpers.sendApprovalDecision;
let completed = false;
process.on("beforeExit", () => assert.ok(completed));
(async () => {
  await send(approval, "approved");
  assert.equal(bodies[0].acknowledge_stale, undefined);
  for (const { warning, buttons } of cards) {
    assert.equal(warning.textContent, i18n.t("approval.newerMessage"));
    assert.ok(buttons[0].disabled && !buttons[1].disabled && !buttons[2].disabled);
  }
  await send(approval, "approved");
  assert.equal(bodies.length, 1, "an ordinary second click cannot acknowledge a warning");
  await send(approval, "approved", true);
  assert.equal(bodies[1].acknowledge_stale, true);
  for (const card of cards) assert.ok(card.buttons.every(button => button.disabled));
  await send(approval, "denied");
  assert.equal(bodies.length, 2, "a decided Tasks card cannot reactivate while awaiting refresh");
  approval = { ...approval, id: "req_branch" };
  reason = "branch_head_changed";
  await send(approval, "approved");
  for (const { warning, buttons } of cards) {
    assert.equal(warning.textContent, i18n.t("approval.headChanged"));
    assert.ok(buttons[0].disabled && buttons[2].disabled && !buttons[1].disabled);
  }
  await send(approval, "approved", true);
  assert.equal(bodies.length, 3);
  await send(approval, "denied");
  assert.deepEqual(bodies[3], { decision: "denied", always_allow: false });
  for (const card of cards) assert.ok(card.buttons.every(button => button.disabled));
  completed = true;
})();
""")

    def test_approval_structured_preview_css_i18n_and_safe_dom(self) -> None:
        css = frontend_source("css")
        for selector in (
            ".approval-preview {",
            ".approval-preview-header {",
            ".approval-preview-fields {",
            ".approval-preview-body {",
            ".approval-preview-diff {",
            ".approval-diff-add {",
            ".approval-diff-del {",
            ".approval-diff-hunk {",
            ".approval-diff-meta {",
            ".approval-diff-ctx {",
            ".approval-fold-preview-pill {",
        ):
            self.assertIn(selector, css)
        i18n_src = (APP_ROOT / "static" / "i18n.js").read_text(encoding="utf-8")
        for needle in (
            '"approval.preview": "Preview"',
            '"approval.preview": "预览"',
            '"approval.previewBody": "Content"',
            '"approval.previewBody": "内容"',
            '"approval.previewDiff": "Diff"',
            '"approval.previewDiff": "变更"',
            '"approval.previewExpand": "Expand"',
            '"approval.previewExpand": "展开"',
            '"approval.previewCollapse": "Collapse"',
            '"approval.previewCollapse": "收起"',
        ):
            self.assertIn(needle, i18n_src)
        approvals_js = (APP_ROOT / "static" / "app" / "approvals.js").read_text(encoding="utf-8")
        preview_fn = approvals_js.split("function buildApprovalPreview(", 1)[1].split("function buildApprovalCard(", 1)[0]
        self.assertNotIn("innerHTML", preview_fn)
        self.assertIn("textContent", preview_fn)

    def test_attachment_rail_and_sent_gallery_css_are_scoped(self) -> None:
        css = frontend_source("css")
        rail = css.split(".composer-attachments {", 1)[1].split("}", 1)[0]
        for declaration in ("flex-wrap: nowrap;", "align-items: center;", "flex-shrink: 0;",
                            "overflow-x: auto;", "overflow-y: hidden;"):
            self.assertIn(declaration, rail)
        tile = css.split(".att-chip-image {", 1)[1].split("}", 1)[0]
        self.assertIn("width: 52px;", tile)
        self.assertIn("height: 52px;", tile)
        single = css.split(".msg-att-img-btn img {", 1)[1].split("}", 1)[0]
        self.assertIn("max-width: 210px;", single)
        gallery = css.split(".msg-attachments-multiple-images .msg-att-img-btn img {", 1)[1].split("}", 1)[0]
        self.assertIn("aspect-ratio: 1;", gallery)
        self.assertIn("object-fit: cover;", gallery)

    def test_app_js_syntax_valid(self) -> None:
        for path in sorted([*STATIC_ROOT.glob("*.js"), *STATIC_ROOT.glob("app/*.js")]):
            res = subprocess.run(
                ["node", "--check", str(path)],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(res.returncode, 0, f"{path.name}: {res.stderr}")

    def test_frontend_contains_no_emoji(self) -> None:
        """Reject emoji and presentation marks in every shipped text asset."""
        script = r"""
const fs = require("node:fs");
const path = require("node:path");

const root = process.argv[1];
const entities = new Map(Object.entries(JSON.parse(fs.readFileSync(0, "utf8"))));
const pngSignature = Buffer.from("89504e470d0a1a0a", "hex");
const woff2Signature = Buffer.from("wOF2", "ascii");
// Unmodified third-party engines: KaTeX embeds LaTeX math symbol tables (e.g., \leftrightarrow, \flat,
// \spadesuit) whose codepoints overlap Unicode's Emoji property, and docx-preview marks Word comment
// references with a speech balloon (Terrace disables comment rendering). CodeMirror's text handling
// names the emoji variation selector (U+FE0F) to measure grapheme clusters. Terrace's own files and the
// vendored CSS/LICENSE files remain scanned. Mermaid includes diagram icons and its HTML
// label plugin includes an HTML entity table. Highlight.js grammars include Unicode identifier ranges.
const vendorEngines = new Set(["static/vendor/katex/katex.min.js", "static/vendor/docx-preview/docx-preview.min.js",
  "static/vendor/codemirror/codemirror.min.js", "static/vendor/mermaid/mermaid.min.js",
  "static/vendor/mermaid/html-labels.min.js", "static/vendor/hljs/highlight.min.js"]);
const utf8 = new TextDecoder("utf-8", { fatal: true });
const violations = [];
// Allow plain ASCII keycap bases, the external-link arrow, and the check mark.
const textGlyphs = new Set([0x2197, 0x2713]);
const blocked = /\p{Emoji}|[\u{1F000}-\u{1FAFF}\u2600-\u27BF\u231A-\u231B\u23E9-\u23FA\uFE0F\u20E3]/u;

function fromCodepoint(raw, codepoint) {
  return codepoint <= 0x10FFFF ? String.fromCodePoint(codepoint) : raw;
}

function decodeEscapes(line, extension) {
  if ([".js", ".mjs", ".cjs", ".json", ".webmanifest"].includes(extension)) {
    line = line.replace(/\\(?:\\|u\{([\da-f]{1,6})\}|u([\da-f]{4})|x([\da-f]{2}))/gi,
      (raw, braced, short, byte) => fromCodepoint(raw, parseInt(braced ?? short ?? byte, 16)));
  } else if (extension === ".css") {
    line = line.replace(/\\(?:\\|([\da-f]{1,6})[ \t]?)/gi,
      (raw, hex) => fromCodepoint(raw, parseInt(hex, 16)));
  }
  return line.replace(/&(?:#(?:x([\da-f]+)|(\d+));?|([a-z][\da-z]*;?))/gi,
    (raw, hex, decimal, entity) => entity
      ? entities.get(entity) ?? raw
      : fromCodepoint(raw, hex ? parseInt(hex, 16) : Number(decimal)));
}

function scan(dir) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const file = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      scan(file);
      continue;
    }
    const bytes = fs.readFileSync(file);
    const extension = path.extname(file);
    if (extension === ".png" && bytes.subarray(0, 8).equals(pngSignature)) continue;
    if (extension === ".woff2" && bytes.subarray(0, 4).equals(woff2Signature)) continue;

    const relative = path.relative(path.dirname(root), file).split(path.sep).join("/");
    if (vendorEngines.has(relative)) continue;
    const lines = utf8.decode(bytes).split(/\r\n?|\n/);
    for (const [index, line] of lines.entries()) {
      for (const char of decodeEscapes(line, extension)) {
        const value = char.codePointAt(0);
        if (relative === "static/vendor/three/LICENSE" && value === 0x00A9) continue; // Upstream copyright sign.
        if (value <= 0x7F || textGlyphs.has(value) || !blocked.test(char)) continue;
        const codepoint = value.toString(16).toUpperCase().padStart(4, "0");
        violations.push(relative + ":" + (index + 1) + ": U+" + codepoint);
      }
    }
  }
}

scan(root);
if (violations.length) {
  console.error(violations.join("\n"));
  process.exitCode = 1;
}
"""
        res = subprocess.run(
            ["node", "-e", script, str(APP_ROOT / "static")],
            input=json.dumps(html5),
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(res.returncode, 0, res.stderr)

    def test_i18n_catalog_parity_and_references(self) -> None:
        """Verify complete en/zh key parity, placeholder parity, and zero missing keys in HTML/JS."""
        script = r"""
const fs = require("fs");
const i18n = require(process.argv[1]);
const html = fs.readFileSync(process.argv[2], "utf8");
const js = process.argv.slice(3).map(path => fs.readFileSync(path, "utf8")).join("\n");

const en = i18n.MESSAGES.en;
const zh = i18n.MESSAGES.zh;
if (!en || !zh) throw new Error("Missing en or zh dictionary");

const enKeys = Object.keys(en).sort();
const zhKeys = Object.keys(zh).sort();
const missingInZh = enKeys.filter((k) => !(k in zh));
const extraInZh = zhKeys.filter((k) => !(k in en));
if (missingInZh.length) throw new Error("Missing in zh: " + missingInZh.join(", "));
if (extraInZh.length) throw new Error("Extra in zh: " + extraInZh.join(", "));

for (const k of enKeys) {
  if (!String(en[k]).trim()) throw new Error(`Empty en value for ${k}`);
  if (!String(zh[k]).trim()) throw new Error(`Empty zh value for ${k}`);
  const enVars = [...String(en[k]).matchAll(/\{(\w+)\}/g)].map((m) => m[1]).sort().join(",");
  const zhVars = [...String(zh[k]).matchAll(/\{(\w+)\}/g)].map((m) => m[1]).sort().join(",");
  if (enVars !== zhVars) throw new Error(`Placeholder mismatch for ${k}: en=[${enVars}] zh=[${zhVars}]`);
}

// Verify every data-i18n* attribute in index.html exists in catalog
for (const m of html.matchAll(/data-i18n(?:-[a-z]+)?="([^"]+)"/g)) {
  if (!(m[1] in en)) throw new Error(`HTML references unknown i18n key: ${m[1]}`);
}

// Verify every literal tr("...") call in the first-party scripts exists in the catalog
for (const m of js.matchAll(/\btr\(\s*"([^"]+)"/g)) {
  if (!(m[1] in en)) throw new Error(`JS references unknown i18n key: ${m[1]}`);
}

// These namespaces use template keys for runtime data values.
const dynamicKeys = new Set([
  ...["running", "waiting_user", "done", "resolved", "error", "idle"].map(status => "status." + status),
  ...["file", "upload", "note", "artifact", "evidence"].map(kind => "library.kind." + kind),
  ...["off", "pending", "running", "passed", "failed", "unknown", "stale"].map(status => "land.check." + status),
  ...["thread_busy", "open_request", "worker_dirty", "base_dirty", "head_changed", "base_changed",
    "needs_rebase", "rebase_conflict", "git_state", "unmerged", "no_commits", "resolved",
    "check_required", "check_unconfigured", "merge_history", "cleanup_files", "worktree_cleaned"].map(reason => "land.reason." + reason),
  ...["iso", "front", "right", "top", "fit", "section", "measure", "clear", "parts", "part", "grid",
    "wire", "first", "second", "distance", "dimensions", "triangles", "webgl", "error", "x", "y", "z"]
    .map(key => "model3d." + key),
  "page.title",
]);
const unused = enKeys.filter(k => !dynamicKeys.has(k) && !js.includes(JSON.stringify(k))
  && !html.includes(JSON.stringify(k)));
if (unused.length) throw new Error("Unused i18n keys: " + unused.join(", "));

// Verify runtime switching & variable interpolation
i18n.setLang("en");
if (i18n.t("sidebar.resolvedCount", { n: 3 }) !== "Resolved (3)") {
  throw new Error("EN interpolation failed");
}
if (i18n.t("read.divider") !== "New") throw new Error("Wrong EN unread divider label");
if (i18n.t("project.unreadCount", { n: 3 }) !== "3 unread") throw new Error("Wrong EN project unread label");
i18n.setLang("zh");
if (i18n.t("sidebar.resolvedCount", { n: 3 }) !== "已解决 (3)") {
  throw new Error("ZH interpolation failed");
}
if (i18n.t("read.divider") !== "新") throw new Error("Wrong ZH unread divider label");
if (i18n.t("project.unreadCount", { n: 3 }) !== "3 条未读") throw new Error("Wrong ZH project unread label");

console.log(`I18N_OK:${enKeys.length}`);
"""
        res = subprocess.run(
            [
                "node",
                "-e",
                script,
                str(APP_ROOT / "static" / "i18n.js"),
                str(APP_ROOT / "static" / "index.html"),
                *map(str, frontend_scripts()),
            ],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
        self.assertIn("I18N_OK:", res.stdout)

    def test_all_js_dom_ids_exist_in_index_html(self) -> None:
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        js = frontend_source("js")
        html_ids = set(re.findall(r'\bid="([^"]+)"', html))
        js_ids = set(re.findall(r'\$\("([^"]+)"\)', js))
        missing = sorted(js_ids - html_ids)
        self.assertEqual(missing, [], f"DOM IDs referenced in JS but missing from index.html: {missing}")

    def test_slash_menu_has_accessible_composer_markup(self) -> None:
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        composer = html.split('id="composer-box"', 1)[1].split("</footer>", 1)[0]
        self.assertRegex(
            composer,
            r'<div\s+id="composer-input"[^>]*contenteditable="plaintext-only"[^>]*role="textbox"[^>]*aria-multiline="true"[^>]*aria-controls="composer-slash-menu"[^>]*></div>',
        )
        self.assertRegex(
            composer,
            r'<div id="composer-slash-menu" class="slash-menu hidden" role="listbox" data-i18n-aria="slash.label"',
        )

    def test_project_pin_markup(self) -> None:
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        pin = html.index('id="pinned-projects-section"')
        self.assertLess(html.index('id="project-switcher-popover"'), pin)
        self.assertLess(pin, html.index('id="coordinator-slot"'))
        self.assertRegex(html, r'<section [^>]*id="pinned-projects-section"[^>]* hidden')
        self.assertRegex(html, r'<input type="checkbox" id="pf-pinned"')

    def test_new_workspace_panel_markup(self) -> None:
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        project_form = html.split('<form id="project-form"', 1)[1].split("</form>", 1)[0]
        self.assertIn('id="new-workspace-panel" class="inline-form hidden"', project_form)
        self.assertRegex(project_form, r'<input[^>]*id="nw-init-git" checked')
        for button_id in ("btn-toggle-new-workspace", "btn-cancel-new-workspace", "btn-create-workspace"):
            self.assertRegex(project_form, rf'<button type="button" id="{button_id}"')

    def test_swipe_hint_markup_and_asset_version(self) -> None:
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        self.assertRegex(html, r'<div id="swipe-hint" class="swipe-hint hidden" aria-hidden="true">')
        self.assertIn('id="swipe-hint-label"', html)
        for ext in ("css", "js"):
            lazy = [STATIC_ROOT / "model3d-viewer.js"] if ext == "js" else []
            self.assertCountEqual(frontend_assets(ext) + lazy, STATIC_ROOT.glob(f"*.{ext}"))
            for asset in frontend_assets(ext):
                self.assertIn(f'static/{asset.name}?v=78"', html)
        scripts = [path.name for path in frontend_assets("js")]
        self.assertLess(scripts.index("dom.js"), scripts.index("math.js"))
        self.assertLess(html.index("static/vendor/hljs/highlight.min.js?v=11.11.1"), html.index("static/code-highlight.js"))
        self.assertLess(scripts.index("code-highlight.js"), scripts.index("preview.js"))
        for name in ("dom.js", "i18n.js", "usage.js", "preview.js", "channel-plan.js"):
            self.assertLess(scripts.index(name), scripts.index("app.js"))

    def test_model3d_preview(self):
        self.run_frontend_node(r"""
const context = {projectId: "p", threadId: "t"};
for (const ext of ["glb", "STL", "3mf", "obj"]) {
  const name = "part." + ext;
  const link = "[model](" + name + ")";
  assert.ok(renderMarkdown(link, undefined, context).includes('data-preview-path="' + name + '"'));
  assert.doesNotMatch(renderMarkdown(link, undefined, {external:true}), /data-preview-path/);
  assert.doesNotMatch(renderMarkdown(link, undefined, {projectId:null}), /data-preview-path/);
  const file = normalizeFileInfo({name, preview_kind:"model3d", raw_url:"/raw", download_url:"/download"});
  assert.equal(file.editable, false);
  assert.equal(file.preview_kind, "model3d");
}
for (const [lang, label] of [["zh","剖面"], ["en","Section"]]) {
  i18n.setLang(lang);
  assert.equal(i18n.t("model3d.section"), label);
}
""")
        preview = (STATIC_ROOT / "preview.js").read_text()
        self.assertIn('kind === "model3d"', preview)
        self.assertIn('await import("./model3d-viewer.js")', preview)
        self.assertIn("fpState?.disposeModel?.()", preview.split("function closeFile()")[1])
        viewer = (STATIC_ROOT / "model3d-viewer.js").read_text()
        self.assertIn("return { setTheme, resize, dispose }", viewer)
        self.assertIn("renderer?.forceContextLoss()", viewer)
        self.assertNotIn('src="static/model3d-viewer.js', (STATIC_ROOT / "index.html").read_text())

    def test_app_modules_are_in_the_import_map(self) -> None:
        html = (STATIC_ROOT / "index.html").read_text(encoding="utf-8")
        self.assertIn('<script type="module" src="static/app.js?v=78"></script>', html)
        importmap = html.split('<script type="importmap">', 1)[1].split("</script>", 1)[0]
        self.assertLess(html.index('<script type="importmap">'), html.index('src="static/app.js?v=78"'))
        imports = json.loads(importmap)["imports"]
        modules = sorted(path.name for path in (STATIC_ROOT / "app").glob("*.js"))
        self.assertTrue(modules)
        # Vendored bundles a module imports are pinned by hand to their upstream version.
        vendor = {"./static/vendor/codemirror/codemirror.min.js": "./static/vendor/codemirror/codemirror.min.js?v=6.44.2"}
        vendor["./static/vendor/three/three-viewer.min.js"] = "./static/vendor/three/three-viewer.min.js?v=0.184.0"
        vendor["./static/model3d-viewer.js"] = "./static/model3d-viewer.js?v=78"
        self.assertEqual(
            imports,
            {**{f"./static/app/{name}": f"./static/app/{name}?v=78" for name in modules}, **vendor},
        )

    def test_app_modules_parse_and_link(self) -> None:
        """Parse every module with V8 and resolve every import; node --check misses module early errors."""
        script = r"""
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const context = vm.createContext({});
const modules = new Map();
function load(file) {
  if (!modules.has(file)) {
    modules.set(file, new vm.SourceTextModule(fs.readFileSync(file, "utf8"), { identifier: file, context }));
  }
  return modules.get(file);
}
const appDir = path.dirname(process.argv[2]);
const vendorDir = path.join(path.dirname(appDir), "vendor");
function linker(specifier, referencing) {
  const target = path.resolve(path.dirname(referencing.identifier), specifier);
  // Modules import each other, plus vendored ES bundles under static/vendor/.
  if (specifier.startsWith("./") && path.dirname(target) === appDir) return load(target);
  if (specifier.startsWith("../vendor/") && target.startsWith(vendorDir + path.sep)) return load(target);
  throw new Error(`${referencing.identifier}: unexpected import ${specifier}`);
}
(async () => {
  await load(process.argv[1]).link(linker);
  // Lazily loaded modules (dynamic import) are linked as entries of their own.
  const onDisk = fs.readdirSync(appDir).filter((name) => name.endsWith(".js")).map((name) => path.join(appDir, name));
  for (const file of onDisk) if (load(file).status === "unlinked") await load(file).link(linker);
  const linked = [...modules.keys()].filter((file) => path.dirname(file) === appDir).length;
  if (linked !== onDisk.length) throw new Error(`linked ${linked} of ${onDisk.length} modules`);
  console.log(`LINKED:${modules.size}`);
})().catch((err) => { console.error(err); process.exit(1); });
"""
        res = subprocess.run(
            ["node", "--experimental-vm-modules", "-e", script, str(STATIC_ROOT / "app.js"), str(STATIC_ROOT / "app" / "boot.js")],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
        self.assertIn("LINKED:", res.stdout)

    def test_reset_session_modal_markup_and_i18n(self) -> None:
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        js = frontend_source("js")
        i18n_src = (APP_ROOT / "static" / "i18n.js").read_text(encoding="utf-8")
        modal = html.split('<div id="modal-reset-session" class="modal-backdrop hidden">', 1)[1].split("</div>\n  </div>", 1)[0]
        self.assertIn('role="dialog"', modal)
        self.assertIn('aria-modal="true"', modal)
        self.assertIn('aria-labelledby="reset-session-title"', modal)
        self.assertIn('aria-describedby="reset-session-desc"', modal)
        self.assertIn('id="reset-session-form"', modal)
        self.assertIn('id="reset-session-thread"', modal)
        self.assertIn('id="btn-reset-session-cancel"', modal)
        self.assertIn('id="btn-reset-session-confirm"', modal)
        self.assertIn('openResetSessionModal(pane', js)
        self.assertNotIn("window.confirm", js)
        for needle in (
            '"resetModal.title": "Reset session?"',
            '"resetModal.title": "重置会话上下文？"',
            '"resetModal.confirm": "Reset session"',
            '"resetModal.confirm": "重置会话"',
        ):
            self.assertIn(needle, i18n_src)

    def test_inline_artifact_polish_css_and_i18n(self) -> None:
        css = frontend_source("css")
        i18n_src = (APP_ROOT / "static" / "i18n.js").read_text(encoding="utf-8")
        for selector in (
            ".md-doc-card-strip",
            ".md-doc-card {",
            ".md-doc-card-badge",
            ".md-doc-card-name",
            ".system-alert-card",
            ".system-alert-icon",
            ".worker-plan-step-icon",
        ):
            self.assertIn(selector, css)
        thread_link_rule = css.split(".md-body .thread-ref-link {", 1)[1].split("}", 1)[0]
        self.assertIn("border: 0;", thread_link_rule)
        self.assertIn("background: transparent;", thread_link_rule)
        table_wrap_rule = css.split(".md-table-wrap {", 1)[1].split("}", 1)[0]
        self.assertIn("border: 0;", table_wrap_rule)
        self.assertIn("background: transparent;", table_wrap_rule)
        for needle in (
            '"docCard.badge": "MD"',
            '"docCard.empty": "Empty document"',
            '"docCard.empty": "空文档"',
            '"alert.auth.title": "Authentication required"',
            '"alert.auth.title": "需要重新认证"',
            '"alert.quota.title": "Quota or billing limit reached"',
            '"alert.quota.title": "额度或账户状态受限"',
        ):
            self.assertIn(needle, i18n_src)

    def test_composer_runtime_picker_markup(self) -> None:
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        css = frontend_source("css")
        i18n_src = (APP_ROOT / "static" / "i18n.js").read_text(encoding="utf-8")
        composer = html.split('id="composer-wrap"', 1)[1].split("</footer>", 1)[0]
        self.assertNotIn("<select", composer)
        self.assertNotIn('id="btn-effort-picker"', composer)
        self.assertNotIn('id="effort-picker-menu"', composer)
        self.assertNotIn("effort-picker-trigger", html)
        self.assertNotIn("effort-picker-menu", html)
        self.assertIn('id="tf-effort"', html)
        self.assertRegex(composer, r'id="btn-runtime-picker"[^>]*aria-controls="runtime-picker-menu"')
        self.assertIn('class="runtime-picker-effort-badge hidden"', composer)
        self.assertRegex(composer, r'id="runtime-picker-menu"[^>]*role="dialog"')
        self.assertRegex(composer, r'id="runtime-picker-tabs"[^>]*role="tablist"')
        self.assertRegex(composer, r'id="runtime-picker-models"[^>]*role="listbox"')
        self.assertRegex(composer, r'id="runtime-picker-effort"[^>]*class="runtime-picker-effort hidden"')
        self.assertRegex(composer, r'id="runtime-picker-effort-label"[^>]*data-i18n="runtimePicker\.effort"')
        self.assertRegex(
            composer,
            r'id="runtime-picker-effort-group"[^>]*role="radiogroup"[^>]*aria-labelledby="runtime-picker-effort-label"',
        )
        self.assertNotIn(".effort-picker-trigger", css)
        self.assertNotIn(".effort-picker-menu", css)
        self.assertIn(".runtime-picker-effort-group", css)
        self.assertIn(".runtime-picker-effort-btn", css)
        self.assertIn("background-clip: padding-box;", css.split(".runtime-picker-menu {", 1)[1].split("}", 1)[0])
        self.assertIn("isolation: isolate;", css.split(".messages-container {", 1)[1].split("}", 1)[0])
        self.assertIn("z-index: 20;", css.split(".composer-wrap {", 1)[1].split("}", 1)[0])
        self.assertIn("z-index: 30;", css.split(".runtime-picker-menu {", 1)[1].split("}", 1)[0])
        self.assertIn("z-index: 30;", css.split(".slash-menu {", 1)[1].split("}", 1)[0])
        self.assertNotIn("推理强度", i18n_src)
        self.assertEqual(i18n_src.count('"runtimePicker.effort": "Effort"'), 2)
        self.assertEqual(i18n_src.count('"effort.default": "Default"'), 2)
        self.assertEqual(i18n_src.count('"effort.minimal": "Minimal"'), 2)
        self.assertEqual(i18n_src.count('"effort.low": "Low"'), 2)
        self.assertEqual(i18n_src.count('"effort.medium": "Medium"'), 2)
        self.assertEqual(i18n_src.count('"effort.high": "High"'), 2)
        self.assertEqual(i18n_src.count('"effort.xhigh": "XHigh"'), 2)
        self.assertEqual(i18n_src.count('"effort.max": "Max"'), 2)
        self.assertEqual(i18n_src.count('"effort.ultra": "Ultra"'), 2)
        self.assertIn('"composer.effortTitle": "Effort"', i18n_src)
        self.assertIn('"composer.effortLabel": "Effort: {level}"', i18n_src)
        self.assertIn('id="pp-coord-effort"', html)
        self.assertIn('id="pp-worker-effort"', html)
        self.assertIn('id="pf-coord-effort"', html)
        self.assertIn('id="pf-worker-effort"', html)
        self.assertIn('"project.coordEffort": "Coordinator Effort"', i18n_src)
        self.assertIn('"project.coordEffort": "协调者 Effort"', i18n_src)
        self.assertIn('"project.workerEffort": "Default Worker Effort"', i18n_src)
        self.assertIn('"project.workerEffort": "默认工作线程 Effort"', i18n_src)
        self.assertIn(".form-row-3 {", css)

        # WebKit/iOS Safari flex-collapse & button intrinsic-width guards for the composer runtime pill.
        selectors_base = re.search(r"(?m)^\.composer-selectors\s*\{([^}]+)\}", css)
        self.assertIsNotNone(selectors_base)
        self.assertIn("flex: 1 1 auto;", selectors_base.group(1))
        self.assertIn("min-width: 0;", selectors_base.group(1))
        self.assertRegex(css, r"(?m)^\.composer-selectors > \.icon-btn\s*\{[^}]*flex-shrink:\s*0\s*;")

        # Single-row composer bar on mobile and narrow split panes (no 2-row running stack or wrap).
        self.assertNotIn("@media (max-width: 900px)", css)
        self.assertNotIn(".has-conversation-split .composer-box.is-running .composer-bar { flex-wrap: wrap; }", css)
        narrow_container = css.split("@container (max-width: 479.98px)", 1)[1].split("\n}\n", 1)[0]
        self.assertIn(".runtime-picker-driver { display: none; }", narrow_container)
        self.assertIn(".btn-steer-label", narrow_container)

        mobile_760 = css.split("@media (max-width: 760px)", 1)[1].split("@container", 1)[0]
        mobile_selectors = re.search(r"\.composer-selectors\s*\{([^}]+)\}", mobile_760)
        self.assertIsNotNone(mobile_selectors)
        self.assertIn("flex: 1 1 auto;", mobile_selectors.group(1))
        self.assertNotIn("flex: 1;", mobile_selectors.group(1))

        trigger_rule = re.search(r"(?m)^\.runtime-picker-trigger\s*\{([^}]+)\}", css)
        self.assertIsNotNone(trigger_rule)
        trigger_body = trigger_rule.group(1)
        self.assertIn("display: flex;", trigger_body)
        self.assertIn("flex: 0 1 auto;", trigger_body)
        self.assertIn("min-width: 0;", trigger_body)
        self.assertIn("max-width: 360px;", trigger_body)
        self.assertIn("gap: 0;", trigger_body)
        self.assertIn("-webkit-appearance: none;", trigger_body)
        self.assertIn("appearance: none;", trigger_body)
        # Never put a percentage inside max-width on the <button> trigger (WebKit collapses it to "o...").
        self.assertNotRegex(trigger_body, r"max-width:[^;]*%")

        label_rule = re.search(r"(?m)^\.runtime-picker-label,\s*\n\.runtime-picker-option-label\s*\{([^}]+)\}", css)
        self.assertIsNotNone(label_rule)
        self.assertIn("flex: 0 1 auto;", label_rule.group(1))
        self.assertIn("min-width: 0;", label_rule.group(1))
        self.assertIn("overflow: hidden;", label_rule.group(1))
        self.assertIn("text-overflow: ellipsis;", label_rule.group(1))
        self.assertIn("white-space: nowrap;", label_rule.group(1))

    def test_queue_composer_markup_and_mobile_action_layout(self) -> None:
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        css = frontend_source("css")
        self.assertRegex(
            html,
            r'id="composer-box"[^>]*>\s*<div id="composer-queue" class="composer-queue hidden"></div>'
            r'\s*<div id="composer-attachments"',
        )
        self.assertRegex(
            html,
            r'(?s)class="composer-buttons">\s*<button id="btn-stop" type="button" class="btn-stop-circle hidden"[^>]*>.*?</button>'
            r'\s*<button id="btn-steer" type="button" class="btn btn-steer btn-xs hidden"[^>]*>'
            r'.*?</button>\s*<button id="btn-send"',
        )
        composer_bar = re.search(r"(?m)^\.composer-bar\s*\{([^}]+)\}", css)
        self.assertIsNotNone(composer_bar)
        self.assertNotIn("border-top:", composer_bar.group(1))
        self.assertIn(".composer-box.is-running:not(.has-draft) :is(.btn-send-circle, .btn-steer)", css)
        self.assertIn(".btn-stop-circle {", css)
        self.assertNotIn(".btn-stop-pill", css)
        self.assertIn(".tool-state.interrupted", css)
        self.assertIn(".btn-send-circle.is-queue-mode", css)

        self.run_frontend_node(r"""
const makeClassList = () => {
  const set = new Set();
  return {
    add: (...cs) => cs.forEach((c) => set.add(c)),
    remove: (...cs) => cs.forEach((c) => set.delete(c)),
    toggle: (c, force) => {
      const next = force === undefined ? !set.has(c) : Boolean(force);
      if (next) set.add(c);
      else set.delete(c);
      return next;
    },
    contains: (c) => set.has(c),
  };
};
const paneEls = new Map();
const paneEl = (id) => {
  if (!paneEls.has(id)) paneEls.set(id, { id, tagName: "DIV", textContent: "", disabled: false, classList: makeClassList() });
  return paneEls.get(id);
};
const pane = { activeThreadId: "thr_draft_toggle", el: paneEl };
const box = paneEl("composer-box");
const input = paneEl("composer-input");
const send = paneEl("btn-send");

setComposerInputValue(input, "");
syncComposerSendReady(pane);
assert.equal(box.classList.contains("has-draft"), false);
assert.equal(send.classList.contains("is-ready"), false);

setComposerInputValue(input, "Steer note");
syncComposerSendReady(pane);
assert.equal(box.classList.contains("has-draft"), true);
assert.equal(send.classList.contains("is-ready"), true);

setComposerInputValue(input, "   ");
syncComposerSendReady(pane);
assert.equal(box.classList.contains("has-draft"), false);
assert.equal(send.classList.contains("is-ready"), false);

state.uploadsInFlight.thr_draft_toggle = 1;
send.disabled = true;
syncComposerSendReady(pane);
assert.equal(box.classList.contains("has-draft"), true);
assert.equal(send.classList.contains("is-ready"), false);

delete state.uploadsInFlight.thr_draft_toggle;
send.disabled = false;
state.attachmentsByThread.thr_draft_toggle = [{ id: "att_1" }];
syncComposerSendReady(pane);
assert.equal(box.classList.contains("has-draft"), true);
assert.equal(send.classList.contains("is-ready"), true);
""")

    def test_scrollable_flex_column_rows_keep_their_height(self) -> None:
        css = frontend_source("css")
        for container, rows in (
            (".activity-tools-inner", (".tool-card",)),
            (".thread-list", (".thread-item",)),
            (".resolved-list", (".thread-item",)),
            (".panel-list", (".info-card",)),
            (".diff-summary", (".diff-file-row",)),
            (".messages-container", (".msg-wrap", ".bg-group-wrap", ".unread-divider")),
        ):
            with self.subTest(container=container):
                container_rules = re.search(rf"(?m)^{re.escape(container)}\s*\{{([^}}]+)\}}", css)
                self.assertIsNotNone(container_rules)
                self.assertIn("display: flex;", container_rules[1])
                self.assertIn("flex-direction: column;", container_rules[1])
                self.assertIn("overflow-y: auto;", container_rules[1])
                for row in rows:
                    self.assertRegex(css, rf"(?m)^{re.escape(row)}\s*\{{[^}}]*flex-shrink:\s*0\s*;")

    def test_css_scroll_and_collapse_invariants(self) -> None:
        css = frontend_source("css")
        code_rules = re.search(r"\.md-body pre code\s*\{([^}]+)\}", css)[1]
        self.assertIn("white-space: pre-wrap;", code_rules)
        self.assertIn("overflow-wrap: anywhere;", code_rules)
        self.assertIn("grid-template-rows: minmax(0, 1fr);", css)
        self.assertIn("height: 100vh;", css)
        self.assertIn("height: var(--app-height, 100dvh);", css)
        viewport_rules = re.search(r"html, body\s*\{([^}]+)\}", css)[1]
        self.assertIn("overflow: hidden;", viewport_rules)
        self.assertIn("overscroll-behavior: none;", viewport_rules)
        for selector, desktop_cap, mobile_cap in (
            (".composer-wrap", "min(46dvh, 420px,", "min(44dvh, 340px,"),
            (".composer-queue", "min(148px, 18dvh,", "min(104px, 15dvh,"),
            (".composer-input", "min(180px, 22dvh,", "min(132px, 20dvh,"),
        ):
            with self.subTest(selector=selector):
                rules = re.findall(rf"{re.escape(selector)}\s*\{{([^}}]+)\}}", css)
                caps = [rule for rule in rules if "max-height:" in rule]
                self.assertGreaterEqual(len(caps), 2)
                desktop, mobile = caps[:2]
                self.assertIn(f"max-height: {desktop_cap}", desktop)
                self.assertIn(f"max-height: {mobile_cap}", mobile)
                if selector != ".composer-wrap":
                    self.assertIn("overscroll-behavior: contain;", desktop)
                    self.assertIn("-webkit-overflow-scrolling: touch;", desktop)
        # Verify .app-shell and .messages-container prevent horizontal overscroll history navigation
        app_shell = re.search(r"(?m)^\.app-shell\s*\{([^}]+)\}", css)
        self.assertIsNotNone(app_shell)
        assert app_shell is not None
        self.assertIn("overscroll-behavior: none;", app_shell.group(1))
        # Verify .messages-container has min-height: 0, overflow-y: auto, and horizontal overscroll-behavior: none
        m = re.search(r"\.messages-container\s*\{([^}]+)\}", css)
        self.assertIsNotNone(m)
        assert m is not None
        self.assertIn("min-height: 0;", m.group(1))
        self.assertIn("overflow-y: auto;", m.group(1))
        self.assertIn("overscroll-behavior-x: none;", m.group(1))
        self.assertIn("overscroll-behavior-y: contain;", m.group(1))
        transcript = re.search(r"(?m)^\.message-list\s*\{([^}]+)\}", css)[1]
        self.assertIn("display: flex;", transcript)
        self.assertIn("gap: inherit;", transcript)
        composer = re.search(r"(?m)^\.composer-box\s*\{([^}]+)\}", css)[1]
        self.assertIn("justify-content: flex-start;", composer)
        for fixed_area in ("composer-attachments", "composer-queue", "composer-bar"):
            self.assertRegex(css, rf"(?m)^\s*\.{fixed_area}\s*\{{[^}}]*flex-shrink:\s*0\s*;")
        self.assertIn("@container (max-width: 900px) and (max-height: 520px)", css)
        self.assertIn("[data-keyboard-open] .composer-wrap { padding-bottom: 8px; }", css)
        self.assertIn(".activity-fold", css)
        self.assertIn(".event-fold", css)
        self.assertIn(".resolved-section", css)
        # 2-column app shell, Project Page, standalone Diff modal & unified overflow menu invariants
        self.assertIn("@media (max-width: 1180px)", css)
        self.assertNotIn(".drawer-backdrop", css)
        self.assertNotIn(".app-shell.drawer-closed", css)
        self.assertIn(".sidebar-backdrop", css)
        self.assertIn(".header-actions-menu", css)
        self.assertIn(".project-page", css)
        self.assertIn(".modal-diff-card", css)
        self.assertIn(".diff-scope-switcher", css)
        self.assertIn("env(safe-area-inset-bottom)", css)
        self.assertIn("@media (hover: none)", css)
        # Single-row frameless composer actions: circular Stop replaces empty Send while running.
        self.assertIn(".btn-stop-circle", css)
        self.assertIn(".composer-box.is-running:not(.has-draft) :is(.btn-send-circle, .btn-steer)", css)
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        self.assertIn("viewport-fit=cover", html)
        self.assertIn("interactive-widget=resizes-content", html)
        self.assertIn('rel="apple-touch-icon"', html)
        self.assertIn('rel="manifest"', html)
        self.assertNotIn('id="drawer"', html)
        self.assertNotIn('id="drawer-backdrop"', html)
        self.assertNotIn('id="btn-toggle-expand"', html)
        self.assertNotIn('id="token-pill"', html)
        self.assertIn('id="project-page"', html)
        self.assertNotIn('id="btn-project-page"', html)
        self.assertNotIn('id="btn-pp-toggle-sidebar"', html)
        self.assertNotIn('id="btn-project-page-back"', html)
        self.assertIn('id="btn-close-project-page"', html)
        self.assertIn('id="project-token-pill"', html)
        self.assertIn('id="tab-project-settings"', html)
        self.assertIn('id="modal-diff"', html)
        self.assertIn('id="btn-open-diff"', html)
        self.assertNotIn('id="header-branch-review"', html)
        coord_pane = html.split('<main id="coordinator-pane"', 1)[1].split("</main>", 1)[0]
        header_tools = coord_pane.split('<div class="chat-header-tools">', 1)[1].split("</div>", 1)[0]
        self.assertIn('id="btn-open-file"', header_tools)
        self.assertIn('class="icon-btn chat-open-file-toggle"', header_tools)
        self.assertIn('aria-controls="modal-open-file"', header_tools)
        self.assertIn('data-i18n-title="header.openFileTitle"', header_tools)
        self.assertIn('data-i18n-aria="header.openFileTitle"', header_tools)
        self.assertNotIn('id="btn-open-diff"', header_tools)
        header_menu = coord_pane.split('<div id="header-actions-menu"', 1)[1].split("</div>", 1)[0]
        self.assertIn('id="btn-menu-open-file"', header_menu)
        self.assertIn('id="btn-open-diff"', header_menu)
        self.assertLess(header_menu.index('id="btn-menu-open-file"'), header_menu.index('id="btn-open-diff"'))
        worker_git_bar = coord_pane.split('<div id="worker-git-bar"', 1)[1].split('<div id="composer-box"', 1)[0]
        for git_id in ("worker-git-bar-branch", "worker-git-bar-ahead-behind", "worker-git-bar-stat",
                       "worker-git-bar-check", "worker-git-bar-refresh", "worker-git-bar-cleanup",
                       "worker-git-bar-menu-btn", "worker-git-bar-dismiss"):
            self.assertIn(f'id="{git_id}"', worker_git_bar)
        worker_actions_tpl = html.split('<template id="worker-pane-actions">', 1)[1].split("</template>", 1)[0]
        self.assertIn('id="btn-close-worker-pane"', worker_actions_tpl)
        self.assertNotIn('id="btn-worker-new-thread"', worker_actions_tpl)
        self.assertNotIn('id="btn-maximize-worker-pane"', worker_actions_tpl)
        worker_menu_tpl = html.split('<template id="worker-pane-menu-actions">', 1)[1].split("</template>", 1)[0]
        for menu_id in ("btn-worker-new-thread", "btn-maximize-worker-pane",
                        "btn-worker-refresh-branch", "btn-worker-show-git-bar"):
            self.assertIn(f'id="{menu_id}"', worker_menu_tpl)
        project_page = html.split('<div id="project-page"', 1)[1].split("<!-- Modal: Create / Edit Project -->", 1)[0]
        self.assertIn('class="modal-backdrop project-page-backdrop hidden"', html.split('id="project-page"', 1)[1][:80])
        self.assertIn('role="dialog" aria-modal="true" aria-labelledby="project-page-title"', project_page)
        self.assertNotIn('id="btn-open-file"', project_page)
        project_page_right = project_page.split('<div class="project-page-header-right">', 1)[1].split("</div>", 1)[0]
        self.assertIn('id="btn-close-project-page"', project_page_right)
        self.assertEqual(project_page_right.count("<button"), 1)
        self.assertIn(".chat-open-file-toggle.is-active", css)
        self.assertIn(".chat-open-file-toggle:disabled", css)
        self.assertNotIn("#btn-open-file:disabled", css)
        i18n_src = (APP_ROOT / "static" / "i18n.js").read_text(encoding="utf-8")
        self.assertIn('"header.openFileTitle": "Open file (Ctrl/⌘P)"', i18n_src)
        self.assertIn('"header.openFileTitle": "打开文件 (Ctrl/⌘P)"', i18n_src)
        self.assertIn('"composer.placeholderWorker": "Message worker…"', i18n_src)
        self.assertIn('"composer.placeholderWorker": "给工作线程发消息…"', i18n_src)
        self.assertIn('"header.roleCoordinatorCompact": "Coord"', i18n_src)
        self.assertLess(html.index('id="project-page"'), html.index('id="modal-library"'))
        self.assertLess(html.index('id="project-page"'), html.index('id="modal-file-preview"'))
        self.assertLess(html.index('id="project-page"'), html.index('id="modal-open-file"'))
        all_ids = re.findall(r'\bid="([^"]+)"', html)
        self.assertEqual(len(all_ids), len(set(all_ids)), "Duplicate DOM IDs in static/index.html")
        self.assertIn(".app-shell {\n    grid-template-columns: 256px minmax(0, 1fr);", css)
        self.assertIn(".app-shell {\n    grid-template-columns: minmax(0, 1fr);", css)
        # Crisp neutral base palette & dynamic per-project accent invariants (no leftover parchment/olive/terracotta)
        self.assertIn("--bg: #ffffff;", css)
        self.assertIn("--bg: #191919;", css)
        self.assertIn("--accent: var(--project-accent);", css)
        self.assertNotIn("#fbf7ef", css)
        self.assertNotIn("#171812", css)
        self.assertNotIn("#c25e3d", css)

    def test_pwa_manifest_and_app_icons_valid(self) -> None:
        manifest_path = APP_ROOT / "static" / "manifest.webmanifest"
        self.assertTrue(manifest_path.is_file(), "Missing manifest.webmanifest")
        manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
        self.assertEqual(manifest["display"], "standalone")
        self.assertEqual(manifest["start_url"], "../")
        self.assertGreaterEqual(len(manifest.get("icons", [])), 3)
        for ico in manifest["icons"]:
            p = APP_ROOT / "static" / ico["src"]
            self.assertTrue(p.is_file(), f"Missing manifest icon: {ico['src']}")
            if ico["type"] == "image/png":
                self.assertEqual(p.read_bytes()[:8], b"\x89PNG\r\n\x1a\n", f"Invalid PNG header: {p}")
        apple_ico = APP_ROOT / "static" / "icons" / "apple-touch-icon.png"
        self.assertTrue(apple_ico.is_file())
        self.assertEqual(apple_ico.read_bytes()[:8], b"\x89PNG\r\n\x1a\n")

    def test_sidebar_has_only_user_input_active_and_resolved_worker_groups(self) -> None:
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        sidebar = html.split('id="sidebar"', 1)[1].split("</aside>", 1)[0]
        ordered = [sidebar.index(f'id="{group}"') for group in ("attention-group", "worker-list", "resolved-section")]
        self.assertEqual(ordered, sorted(ordered))
        self.assertNotIn('id="land-queue"', sidebar)
        js = frontend_source("js")
        self.assertNotIn("project-land-count", js)

    def test_unified_project_entry_button_and_sidebar_order(self) -> None:
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        css = frontend_source("css")
        js = frontend_source("js")
        i18n_src = (APP_ROOT / "static" / "i18n.js").read_text(encoding="utf-8")

        self.assertNotIn('id="btn-edit-project"', html)
        self.assertNotIn("btn-edit-project", js)
        self.assertNotIn("project-nav-section", html)
        self.assertNotIn(".project-nav-section", css)
        self.assertNotIn(".project-nav-btn", css)
        self.assertNotIn('id="btn-project-page"', html)
        self.assertNotIn("btn-project-page", js)
        self.assertNotIn(".project-entry-btn", css)

        trigger_row = html.split('<div class="project-trigger-row">', 1)[1].split("</div>", 1)[0]
        self.assertIn('id="btn-project-switcher"', trigger_row)
        self.assertEqual(trigger_row.count("<button"), 1)

        # Project Page entry button sits directly adjacent to pin toggle in both pinned and switcher lists.
        self.assertIn("${projectPageButton(project, true)}${projectPinButton(project, true)}", js)
        self.assertIn("${pageBtn}${projectPinButton(project)}", js)
        self.assertIn("project-page-trigger", js)
        self.assertIn(".project-page-trigger", css)
        self.assertIn(".project-page-card", css)

        sidebar = html.split('id="sidebar"', 1)[1].split("</aside>", 1)[0]
        flow = [
            sidebar.index('class="project-trigger-row"'),
            sidebar.index('id="btn-sidebar-search"'),
            sidebar.index('id="pinned-projects-section"'),
            sidebar.index('id="coordinator-slot"'),
            sidebar.index('id="worker-list"'),
            sidebar.index('id="resolved-section"'),
            sidebar.index('id="recents-section"'),
        ]
        self.assertEqual(flow, sorted(flow))

        self.assertIn('"projectPage.nav": "Project & settings"', i18n_src)
        self.assertIn('"projectPage.nav": "项目主页与设置"', i18n_src)
        self.assertIn('"projectPage.openNamed": "Open Project & settings for {name}"', i18n_src)
        self.assertIn('"projectPage.openNamed": "打开「{name}」的项目主页与设置"', i18n_src)
        self.assertIn('"projectPage.close": "Close project & settings"', i18n_src)
        self.assertIn('"projectPage.close": "关闭项目主页与设置"', i18n_src)
        self.assertNotIn('"projectPage.backCoordinator":', i18n_src)
        self.assertNotIn('"project.settings":', i18n_src)

    def test_initial_page_assets_are_local(self) -> None:
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        css = frontend_source("css")
        self.assertNotRegex(html, r'<(?:link|script)\b[^>]*(?:href|src)="(?:https?:)?//')
        self.assertNotIn("@import", css)
        self.assertNotIn("@font-face", css)

    def test_katex_vendor_assets_and_math_wiring(self) -> None:
        vendor = APP_ROOT / "static" / "vendor" / "katex"
        self.assertTrue((vendor / "LICENSE").is_file())
        self.assertTrue((vendor / "katex.min.js").is_file())
        katex_css = (vendor / "katex.min.css").read_text(encoding="utf-8")
        self.assertNotRegex(katex_css, r"https?://|//")
        self.assertNotRegex(katex_css, r"\.(?:woff|ttf)\)")
        font_urls = re.findall(r"url\((fonts/[^)]+)\)", katex_css)
        self.assertGreaterEqual(len(font_urls), 20)
        for rel in font_urls:
            font_path = vendor / rel
            self.assertTrue(font_path.is_file(), f"Missing vendored KaTeX font: {rel}")
            self.assertEqual(font_path.read_bytes()[:4], b"wOF2", f"Invalid woff2 header: {rel}")

        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        self.assertLess(
            html.index('href="static/vendor/katex/katex.min.css'),
            html.index('href="static/styles.css?v=78"'),
        )
        self.assertLess(
            html.index('src="static/vendor/katex/katex.min.js'),
            html.index('src="static/math.js?v=78"'),
        )
        self.assertLess(
            html.index('src="static/math.js?v=78"'),
            html.index('src="static/app.js?v=78"'),
        )
        css = frontend_source("css")
        self.assertIn("/* math rendering */", css)
        math_section = css.split("/* math rendering */", 1)[1]
        self.assertIn(".md-body .md-math-block {", math_section)
        self.assertIn("overflow-x: auto;", math_section)
        self.assertIn("overflow-y: hidden;", math_section)
        self.assertIn(".md-body .md-math-inline", math_section)

    def test_chat_mode_markup_and_translations(self):
        html = (STATIC_ROOT / "index.html").read_text()
        css = (STATIC_ROOT / "chat.css").read_text()
        modules = [(STATIC_ROOT / "app" / name).read_text() for name in ("chat-mode.js", "chat-sidebar.js")]
        self.assertLess(html.index('class="sidebar-top"'), html.index('id="mode-switch"'))
        self.assertLess(html.index('id="mode-switch"'), html.index('class="project-picker-wrap"'))
        for name in ("btn-mode-projects", "btn-mode-chat", "mode-projects-attention", "chat-sidebar",
                     "chat-welcome", "chat-search", "chat-item-menu", "modal-chat-promote"):
            self.assertEqual(html.count(f'id="{name}"'), 1)
        self.assertNotIn("btn-chat-websearch", html)
        self.assertNotIn("chat-websearch-pill", css)
        self.assertNotIn("web_search", modules[0])
        for path in ("chat.css", "app/chat-mode.js", "app/chat-sidebar.js"):
            self.assertIn(f"static/{path}?v=78", html)
        self.assertIn('aria-keyshortcuts="Alt+Shift+N"', html)
        self.assertIn("width: min(var(--conversation-max-width), 100%)", css)
        for theme in ("light", "dark"):
            block = css.split(f':root[data-app-mode="chat"][data-theme="{theme}"]')[1].split("}")[0]
            self.assertRegex(block, r"--project-accent: #[0-9a-f]+ !important;")
        catalog = (STATIC_ROOT / "i18n.js").read_text()
        en, zh = catalog.split("    zh: {")
        pattern = r'"((?:chat|mode)\.[\w.]+|slash\.newChat)":'
        keys = set(re.findall(pattern, en))
        self.assertEqual(keys, set(re.findall(pattern, zh)))
        symbols = re.compile(r"[\U0001F300-\U0001FAFF\u2600-\u26FF\u2700-\u27BF]")
        for text in [css, *modules, *(line for line in (html + catalog).splitlines() if '"chat.' in line or '"mode.' in line)]:
            self.assertIsNone(symbols.search(text))
        used = set(re.findall(r'"((?:mode|chat)\.[\w.]+)"', html + "".join(modules)))
        self.assertFalse(used - keys - {"chat.created", "chat.updated", "chat.deleted"})

    def test_chat_prepaint_and_deep_links(self):
        self.run_frontend_node(r"""
const head = fs.readFileSync("static/index.html", "utf8").split("<script>")[1].split("</script>")[0];
const saved = {terrace_mode: "chat", terrace_last_pid: "atlas", terrace_project_colors: '{"atlas":"rose"}'};
function paint(hash, search = "") {
  const dataset = {};
  vm.runInNewContext(head, {document: {documentElement: {dataset}, getElementById: () => ({})},
    localStorage: {getItem: key => saved[key]}, location: {hash, search}});
  return dataset;
}
assert.equal(paint("").appMode, "chat");
assert.equal(paint("#thread/thr_a").projectAccent, "rose");
assert.equal(paint("", "?project=atlas").projectAccent, "rose");
saved.terrace_mode = "projects";
assert.equal(paint("#chat").projectAccent, undefined);
assert.equal(paint("#chat/chat_a").appMode, "chat");
const {parseModeHash} = win.helpers;
assert.equal(parseModeHash("#chat/chat_01").id, "chat_01");
assert.equal(parseModeHash("#chat").id, "");
for (const hash of ["#thread/thr_1", "#chat/thr_1", "#chat/chat_1/extra"]) assert.equal(parseModeHash(hash), null);
""")

    def test_chat_groups_and_event_isolation(self):
        self.run_frontend_node(r"""
const {groupChatsByRecency, chatListFilter, findThread, storeThread, routeChatEvent, threadApiPath, uploadScope} = win.helpers;
const dates = ["2026-03-08", "2026-03-11", "2026-03-12", "2026-01-31", "2026-03-10"];
const rows = dates.map((d, i) => ({id: "chat_" + i, title: "Title " + i, kind: "chat", role: "chat",
  pinned: i === 4, updated_at: d + "T08:00:00"}));
const before = new Map(rows.slice(0, 2).map(row => [row.id, row]));
const newer = {...rows[1], title: "Updated", updated_at: "2026-04-01"};
const merged = win.helpers.chatModeMergeList(before, [newer, rows[2]], rows.slice(0, 2));
assert.equal(merged.length, 2);
assert.equal(merged.find(row => row.id === rows[1].id).title, "Updated");
assert.ok(merged.some(row => row.id === rows[2].id));
const groups = groupChatsByRecency(rows, new Date(2026, 2, 12, 12));
assert.equal(groups.map(g => g.key).join(), "pinned,today,yesterday,week,older");
assert.equal(chatListFilter(rows, "TITLE 3", new Set(["chat_0"])).length, 2);
state.threads = Object.freeze([Object.freeze({id: "thr_a"})]);
state.chat.threads = rows;
assert.equal(findThread("thr_a").id, "thr_a");
assert.equal(storeThread({...rows[0], pinned: true}), true);
assert.equal(findThread("chat_0").pinned, true);
const event = {thread_id: "chat_0", kind: "chat", project_id: "", thread: {...rows[0], title: "Saved"}};
routeChatEvent("chat.updated", event);
assert.equal(findThread("chat_0").title, "Saved");
routeChatEvent("queue.updated", {...event, queue: [{id: "q"}]});
assert.equal(state.queueByThread.chat_0[0].id, "q");
routeChatEvent("thread.updated", event);
routeChatEvent("chat.updated", {...event, thread: {id: "thr_a", kind: "chat"}});
assert.equal(state.chat.threads.length, 5);
assert.equal(state.threads.length, 1);
assert.equal(uploadScope("chat_0", "proj"), "/api/chats/chat_0/uploads");
assert.equal(uploadScope("thr_a", "proj"), "/api/projects/proj/uploads");
assert.equal(threadApiPath("chat_0", "/queue/q"), "/api/chats/chat_0/queue/q");
""")

    def test_chat_markdown_and_reply_isolation(self):
        self.run_frontend_node(r"""
const {canQuickReply} = win.helpers;
const thread = {id: "chat_example", kind: "chat"};
const text = "[readme](./README.md) ![plot](./plot.png) [task](thread://thr_secret) `thr_secret`";
state.activeProjectId = "proj_example";
const context = {threadId: thread.id};
const workspace = renderMessageMarkdown(text, new Map(), context);
assert.match(workspace, /local-file-ref/);
assert.match(workspace, /api\/projects/);
const chat = renderMessageMarkdown(text, new Map(), {...context, projectId: null});
assert.doesNotMatch(chat, /local-file-ref|api\/projects|data-jump-thread|<img/);
assert.match(chat, /README.md/);
assert.ok(!canQuickReply(thread, {thread_id: thread.id, role: "assistant"}));
""")

    def test_chat_actions_capabilities_and_attention(self):
        self.run_frontend_node(r"""
const {renderModeAttention, chatModeRequestPatch} = win.helpers;
const thread = {id: "chat_1", kind: "chat", role: "chat", driver: "pi", web_search: true, message_count: 2};
const names = filterSlashCommands(parseSlashCommand("/"), {thread, threads: [], isGit: true}).map(c => c.name);
for (const k of ["new", "compact", "export", "model"]) assert.ok(names.includes(k));
for (const k of ["project", "settings", "file", "memory", "library", "merge", "jump"]) assert.ok(!names.includes(k));
state.chat.capabilities = {pi: {chat_supported: true, supports_web_search: false}};
assert.ok(!("web_search" in chatModeRequestPatch(thread, composerRuntime(thread))));
const switched = chatModeRequestPatch(thread, {driver: "codex"});
assert.equal(switched.driver, "codex");
assert.ok(!("web_search" in switched));
let hidden;
sandbox.document.getElementById = id => id === "mode-projects-attention" ?
  {classList: {toggle: (key, value) => { hidden = value; }}} : null;
const hamburger = {dataset: {}};
conversationPanes.coordinator = {el: () => hamburger};
state.appMode = "chat";
renderModeAttention(2);
assert.equal(hidden, false);
assert.equal(hamburger.dataset.attention, "1");
state.appMode = "projects";
renderModeAttention(2);
assert.equal(hidden, true);
assert.equal(hamburger.dataset.attention, undefined);
""")

    def test_connection_dot_only_shows_errors(self) -> None:
        css = frontend_source("css")
        self.assertRegex(css, r"\.conn-dot:not\(\.err\)\s*\{\s*display:\s*none;")
        self.assertRegex(css, r"\.conn-dot\.err\s*\{\s*background:\s*var\(--red\);")

    def test_desktop_sidebar_collapse_markup_css_prepaint_and_wiring(self) -> None:
        html = (STATIC_ROOT / "index.html").read_text(encoding="utf-8")
        css = frontend_source("css")
        i18n_js = (STATIC_ROOT / "i18n.js").read_text(encoding="utf-8")
        module = (STATIC_ROOT / "app/sidebar-collapse.js").read_text(encoding="utf-8")
        events = (STATIC_ROOT / "app/events.js").read_text(encoding="utf-8")
        emoji_re = re.compile(r"[\U0001F300-\U0001FAFF\u2600-\u26FF\u2700-\u27BF]")

        # The collapse button sits beside New, the phone-only close button stays, and both are inline SVG.
        actions = html.split('<div class="sidebar-actions">', 1)[1].split("</div>", 1)[0]
        self.assertLess(actions.index('id="btn-new-project"'), actions.index('id="btn-collapse-sidebar"'))
        self.assertLess(actions.index('id="btn-collapse-sidebar"'), actions.index('id="btn-close-sidebar"'))
        self.assertIn('id="btn-close-sidebar" class="icon-btn mobile-only"', actions)
        collapse = actions.split('id="btn-collapse-sidebar"', 1)[1].split("</button>", 1)[0]
        for token in ('aria-expanded="true"', 'aria-controls="sidebar"', 'data-i18n-title="sidebar.collapseTitle"',
                      'data-i18n-aria="sidebar.collapseTitle"', "<svg", "Ctrl/⌘+"):
            self.assertIn(token, collapse)
        self.assertIsNone(emoji_re.search(actions), actions)

        # Each conversation header (the worker pane is cloned from the coordinator's) leads with the expand
        # button and a quiet dot; the phone hamburger is untouched.
        header = html.split('<main id="coordinator-pane"', 1)[1].split('id="btn-return-coordinator"', 1)[0]
        self.assertLess(header.index('id="btn-toggle-sidebar" class="icon-btn mobile-only"'), header.index('id="btn-expand-sidebar"'))
        expand = header.split('id="btn-expand-sidebar"', 1)[1]
        for token in ('class="icon-btn sidebar-expand-btn"', 'aria-expanded="false"', "<svg", 'class="sidebar-expand-dot"', "Ctrl/⌘+"):
            self.assertIn(token, expand)
        self.assertIsNone(emoji_re.search(expand), expand)

        for needle in (
            '"sidebar.collapseTitle": "Collapse sidebar (Ctrl/⌘+\\\\)"',
            '"sidebar.expandTitle": "Expand sidebar (Ctrl/⌘+\\\\)"',
            '"sidebar.collapseTitle": "收起侧边栏 (Ctrl/⌘+\\\\)"',
            '"sidebar.expandTitle": "展开侧边栏 (Ctrl/⌘+\\\\)"',
        ):
            self.assertIn(needle, i18n_js)

        # CSS only acts above the phone breakpoint and keeps the sidebar's grid cell at zero width.
        block = css.split("Desktop sidebar collapse", 1)[1]
        desktop = block.split("@media not all and (max-width: 760px) {", 1)[1]
        for token in ('--split-sidebar-size: 0px', "grid-template-columns: 0 minmax(0, 1fr)", "visibility: hidden",
                      ".sidebar-expand-btn { display: inline-flex; }",
                      ".has-conversation-split #worker-pane .sidebar-expand-btn { display: none; }"):
            self.assertIn(token, desktop)
        self.assertNotIn("data-sidebar-collapsed", block.split("@media not all and (max-width: 760px) {", 1)[0])

        # The head script sets the attribute before first paint; the stored choice is "1" or "0".
        head = html.split("</head>", 1)[0]
        self.assertIn('localStorage.getItem("terrace_sidebar_collapsed") === "1"', head)
        self.assertIn('document.documentElement.dataset.sidebarCollapsed = "1"', head)
        self.assertIn('const SIDEBAR_COLLAPSED_PREF = "sidebar_collapsed";', module)
        self.assertIn('writePreference(SIDEBAR_COLLAPSED_PREF, collapsed ? "1" : "0")', module)

        # Layout changes keep the reading position, and the shortcut avoids Firefox's Ctrl/Cmd+B.
        change = module.split("keepReadingPosition(() => {", 1)[1].split("});", 1)[0]
        for call in ("applyNotesWidth();", "refreshConversationSplit();"):
            self.assertIn(call, change)
        self.assertIn("sidebarOverlayMq?.matches", module.split("function toggleSidebarCollapsed", 1)[1])
        handler = events.split('plainShortcut && (e.key === "\\\\" || e.code === "Backslash")', 1)[1].split("return;", 1)[0]
        self.assertIn("toggleSidebarCollapsed()", handler)
        self.assertIn("toggleNoteList()", handler)
        self.assertLess(handler.index("toggleNoteList()"), handler.index("toggleSidebarCollapsed()"))
        self.assertNotIn('"b"', handler)

    def test_split_sidebar_open_thread_selection_css_and_js(self) -> None:
        css = frontend_source("css")
        js = frontend_source("js")

        open_rule = css.split(".thread-item.is-open-thread {", 1)[1].split("}", 1)[0]
        for declaration in ("background: var(--bg-card);", "border-color: var(--border);", "box-shadow: var(--shadow-xs);"):
            self.assertIn(declaration, open_rule)
        active_rule = css.split(".thread-item.active {", 1)[1].split("}", 1)[0]
        for declaration in ("background: var(--bg-card);", "border-color: var(--border-strong);", "box-shadow: var(--shadow-xs);"):
            self.assertIn(declaration, active_rule)
        self.assertLess(css.index(".thread-item.is-open-thread {"), css.index(".thread-item.active {"))

        open_name_rule = css.split(".thread-item.is-open-thread .thread-name {", 1)[1].split("}", 1)[0]
        active_name_rule = css.split(".thread-item.active .thread-name {", 1)[1].split("}", 1)[0]
        self.assertIn("font-weight: 560;", open_name_rule)
        self.assertIn("font-weight: 580;", active_name_rule)
        self.assertLess(
            css.index(".thread-item.is-open-thread .thread-name {"),
            css.index(".thread-item.active .thread-name {"),
        )
        self.assertNotIn(".has-conversation-split .is-open-thread:not(.active) .thread-name", css)

        sync_fn = js.split("  function syncThreadItem(", 1)[1].split("    if (el.className !== itemCls)", 1)[0]
        self.assertIn("const openPane = paneForThread(t.id);", sync_fn)
        self.assertIn("hasSplitView() && !state.workerMaximized && isPaneVisible(openPane)", sync_fn)

    def run_frontend_node(self, checks: str) -> None:
        harness = """
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const katex = require(process.argv[1]);
const win = { location: { pathname: "/", protocol: "http:", host: "127.0.0.1:8000" }, katex };
const sandbox = {
  window: win,
  location: win.location,
  katex,
  document: { documentElement: {}, createElement: () => ({}), querySelectorAll: () => [], getElementById: () => null },
  TextEncoder, TextDecoder, performance, URLSearchParams, URL, Blob, File, Headers,
  setTimeout, clearTimeout, setInterval, clearInterval,
};
const privateHelpers = {
  "preview.js": [
    "fileLineSelection", "indentFileText", "normalizeFileInfo", "fileConflict", "parseFileJson",
    "fileWritePayload", "splitPickerPath", "renderImagePreviewStageHtml",
    "isDocxName", "docxZipEntries", "safeDocxHref", "safeDocxImage", "sanitizeDocxCss",
  ],
  "usage.js": ["formatUsageWindow", "usageMeterLabel", "renderUsageQuotas", "usageMeterPacing", "renderUsageEfficiency"],
};
const exposeAppHelpers = `
  window.helpers = {
    groupChatsByRecency, chatListFilter, parseModeHash, routeChatEvent, findThread, storeThread,
    uploadScope, threadApiPath, renderModeAttention, chatModeRequestPatch, chatModeMergeList,
    diskPolicyFromForm, renderSingleToolCardHtml, buildWorkTraceTimeline,
    loadBoard, saveBoard, wireBoard, syncThreadRefLinks, syncWorkerBadges,
    stubFilePreview(open) { preview.openFile = open; },
    buildMessageHoverChrome, replyAuthorLabel, ensureLiveMessage,
    renderMessageElement, channelBadges, isExternalMessage, reconcileMessageOrder, renderConnectedInstances, renderRemotePeers,
    federationDraftButton, fedError, configureFederation, renderFederation,
    setMediaProject(projectId) { state.activeProjectId = projectId; },
    isVideoAttachment, renderLibrary,
    renderMarkdown, renderMessageMarkdown, markdownHtmlCache, renderWorkerReportMarkdown, composerKeyAction, composerMarkdownEdit, composerMessageContent,
    initComposerInput, detectPlaintextOnlySupport,
    setComposerInputPlaceholder, getComposerInputPlaceholder, normalizeEmptyComposerInput,
    getComposerInputValue, setComposerInputValue, getComposerSelection, setComposerSelection,
    noteComposerPointerFocus, consumeComposerPointerFocus, restoreComposerSelectionOnFocus, focusComposerInput,
    getComposerInputState, replaceComposerTextRange, insertComposerPlainText, extractClipboardPlainText,
    domPositionToOffset, offsetToDomPosition,
    canForkCoordinator, buildReplyExcerpt, normalizeReplyTo, buildReplyToPayload, localDateKey, formatDateDividerLabel, groupTimelineItems, extractBlockCopyText, extractBlockExcerpt, selectionPosition,
    canQuickReply, sendQuickReply,
    parseReviewDiff, formatDiffReview, rememberChoice, applyChoiceUpdate,
    parseSlashCommand, filterSlashCommands,
    moveProject, settleProjectOrder, wireShortcutEvents,
    resolveOrReopenThread, wireThreadLifecycleEvents, renderAttention,
    stubThreadNavigation(select) { selectThread = select; setSidebarOpen = () => {}; },
    ...preview,
    ...usage,
    state, conversationPanes, populateDriverSelect, availableRuntime, renderProjectRuntimeFields, applyRuntimeToAllProjects, confirmRuntimeDefaults, submitProjectForm, openRuntimePicker, pinUnreadArrival, restoreDeferredUnread, shouldShowReadDivider, advanceSuppressedReadDivider, desktopSwipeSurface, swipeCanCommit, blockSwipeCanCommit, blockSwipeOffset, rememberApproval,
    supportedEffortsForDriver, findCatalogModel, supportedEffortsForModel, resolveModelSelection, composerRuntime, usesDraftRuntime, formatRuntimeTriggerLabel, populateEffortSelect, resolveProjectRuntimeSelection, estimateContextWindow, fmtCompactTokens, contextRingMetrics,
    wireReadingSetting, normalizeThemePref, resolveEffectiveTheme, parseThemeSlashArgument, nextThemePrefForToggle,
    normalizeCoordRunningMode, effectiveCoordRunningMode, isCoordinatorSteerDefault, composerRunningSendMode, acceptProjectPickerSettings, composerShortcut,
    applyWsHello, sendWsPing, verifyWsLiveness, forceReconnectWs, connectWs, clearWsTimers, refreshWsSnapshot,
    beginCacheRead, finishCacheRead, isFresh, freshThread, projectSnapshotCache, trackCacheEvent,
    installPrefetchedThread, touchLoadedThread, MAX_INACTIVE_THREADS,
    readPaneThread, approvalsByThread, pendingApprovalDecisions, approvalSelections,
    choicesByThread, choiceDrafts, inFlightChoices,
    beginSnapshotSync, renderLoadStatus, activeConversationMessages,
    optimisticMatchesServerMessage, createOptimisticUserMessage, reconcileServerMessage, sendCurrentMessage, actOnQueue, schedulePostSendSync, clearPostSendSync, updateComposerQueue,
    BOOT_CACHED_THREAD, renderMessages, handleMessageScroll, maxMessageScrollTop, clearMessageJump, syncMessageBottom, resizeComposerInput, wireConversationViewport, syncComposerSendReady, renderRecentThreads, renderWorkerPlan, renderComposerQueue, wireSidebarEvents,
    getThreadHistoryState, syncHistoryLoader, loadOlderMessages, snapshotMessageState, mergeThreadMessages, hydratePane, cacheThreadMessages, readThreadCache, OLDER_LOAD_THRESHOLD_PX,
    stageChatFiles, renderPendingAttachments, readDraftAttachments, messagesRenderSignature, forgetThread,
    hasActiveBranchWorker, refreshProjectReviews, scheduleProjectReviews, loadMeta,
    isStandalonePWA, isIOSDevice, isIOSStandalonePWA, parseContentDispositionFilename, inferDownloadMimeType,
    isDownloadAnchor, openSafeFallbackUrl, showDownloadReadyToast, dismissPendingDownloadToast,
    downloadInStandalonePwa, triggerSafeDownload, handleStandalonePwaDownloadClick, wireStandalonePwaDownloads, downloadLink,
    computeSidebarTasksCounts, renderTasksSidebarBadges, renderTasksView, refreshTasksOverview,
    scheduleTasksOverviewRefresh, onCloseTasksModal, renderNeedsYouCard, renderRunningCard, renderRecentDoneCard,
    sendApprovalDecision,
  };
`;
vm.runInNewContext(fs.readFileSync("static/vendor/hljs/highlight.min.js", "utf8"), sandbox);
for (const path of process.argv.slice(2)) {
  const file = require("node:path").basename(path);
  let source = fs.readFileSync(path, "utf8");
  if (privateHelpers[file]) {
    const marker = "    return {";
    const pos = source.lastIndexOf(marker);
    assert.ok(pos >= 0, `Missing factory return in ${file}`);
    const end = pos + marker.length;
    source = source.slice(0, end) + privateHelpers[file].join(", ") + "," + source.slice(end);
  } else if (file === "app.js") {
    assert.ok(source.includes("  boot();"));
    source = source.replace("  boot();", exposeAppHelpers);
  }
  vm.runInNewContext(source, sandbox, { filename: path });
}
const i18n = win.TerraceI18n;
const {
  setMediaProject, isVideoAttachment, renderMarkdown, renderMessageMarkdown, markdownHtmlCache, renderWorkerReportMarkdown, composerKeyAction, composerMarkdownEdit, composerMessageContent,
  initComposerInput, detectPlaintextOnlySupport,
  setComposerInputPlaceholder, getComposerInputPlaceholder, normalizeEmptyComposerInput,
  getComposerInputValue, setComposerInputValue, getComposerSelection, setComposerSelection,
  noteComposerPointerFocus, consumeComposerPointerFocus, restoreComposerSelectionOnFocus, focusComposerInput,
  getComposerInputState, replaceComposerTextRange, insertComposerPlainText, extractClipboardPlainText,
  domPositionToOffset, offsetToDomPosition,
  buildReplyExcerpt, normalizeReplyTo, buildReplyToPayload, localDateKey, formatDateDividerLabel, groupTimelineItems, extractBlockCopyText, extractBlockExcerpt, selectionPosition,
  parseReviewDiff, formatDiffReview, rememberChoice, applyChoiceUpdate,
  parseSlashCommand, filterSlashCommands,
  moveProject, settleProjectOrder, fileLineSelection, indentFileText, normalizeFileInfo,
  fileConflict, parseFileJson, fileWritePayload, splitPickerPath,
  state, conversationPanes, populateDriverSelect, availableRuntime, renderProjectRuntimeFields, applyRuntimeToAllProjects, confirmRuntimeDefaults, submitProjectForm, openRuntimePicker, pinUnreadArrival, restoreDeferredUnread, shouldShowReadDivider, advanceSuppressedReadDivider, desktopSwipeSurface, swipeCanCommit, blockSwipeCanCommit, blockSwipeOffset, rememberApproval,
  supportedEffortsForDriver, findCatalogModel, supportedEffortsForModel, resolveModelSelection, composerRuntime, usesDraftRuntime, formatRuntimeTriggerLabel, populateEffortSelect, resolveProjectRuntimeSelection, estimateContextWindow, fmtCompactTokens, contextRingMetrics, renderImagePreviewStageHtml,
  normalizeThemePref, resolveEffectiveTheme, parseThemeSlashArgument, nextThemePrefForToggle,
  formatUsageWindow, usageMeterLabel, renderUsageQuotas, usageMeterPacing, renderUsageEfficiency,
  normalizeCoordRunningMode, effectiveCoordRunningMode, isCoordinatorSteerDefault, composerRunningSendMode, acceptProjectPickerSettings, composerShortcut,
  applyWsHello, sendWsPing, verifyWsLiveness, forceReconnectWs, connectWs, clearWsTimers,
  optimisticMatchesServerMessage, createOptimisticUserMessage, reconcileServerMessage, sendCurrentMessage, actOnQueue, schedulePostSendSync, clearPostSendSync, updateComposerQueue,
  BOOT_CACHED_THREAD, renderMessages, handleMessageScroll, maxMessageScrollTop, clearMessageJump, syncMessageBottom, resizeComposerInput, wireConversationViewport, syncComposerSendReady, renderRecentThreads, renderWorkerPlan, renderComposerQueue, wireSidebarEvents,
  getThreadHistoryState, syncHistoryLoader, loadOlderMessages, snapshotMessageState, mergeThreadMessages, hydratePane, cacheThreadMessages, readThreadCache, OLDER_LOAD_THRESHOLD_PX,
  stageChatFiles, renderPendingAttachments, readDraftAttachments, messagesRenderSignature, forgetThread,
  hasActiveBranchWorker, refreshProjectReviews, scheduleProjectReviews, loadMeta,
  isStandalonePWA, isIOSDevice, isIOSStandalonePWA, parseContentDispositionFilename, inferDownloadMimeType,
  isDownloadAnchor, openSafeFallbackUrl, showDownloadReadyToast, dismissPendingDownloadToast,
  downloadInStandalonePwa, triggerSafeDownload, handleStandalonePwaDownloadClick, wireStandalonePwaDownloads, downloadLink,
} = sandbox.window.helpers;
"""
        result = subprocess.run(
            [
                "node", "-e", harness + checks,
                str(STATIC_ROOT / "vendor" / "katex" / "katex.min.js"),
                *map(str, frontend_scripts()),
            ],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(result.returncode, 0, result.stderr)

    def run_federation_node(self, checks: str) -> None:
        self.run_frontend_node(r"""
const { renderMessageElement, renderConnectedInstances, renderRemotePeers,
        federationDraftButton, fedError, configureFederation, renderFederation } = win.helpers;
class Element {
  constructor(tag) {
    this.tag = tag;
    this.children = [];
    this.dataset = {};
    this.style = { setProperty() {} };
    this.classList = { add: name => this.className += " " + name, toggle() {} };
    this.isConnected = true;
    this.textContent = "";
  }
  set innerHTML(value) { throw Error("Unexpected HTML sink: " + value); }
  append(...nodes) {
    for (const node of nodes) {
      this.children.push(node);
      node.parentElement = this;
      if (this.tag === "select" && this.children.length === 1) this.value = node.value;
    }
  }
  replaceChildren(...nodes) { this.children = []; this.append(...nodes); }
  setAttribute(k, v) { this[k === "class" ? "className" : k] = v; }
  toggleAttribute() {}
  querySelectorAll() { return []; }
  addEventListener() {}
  showModal() {}
  all() { return [this, ...this.children.flatMap(node => node.all())]; }
  byClass(name) { return this.all().find(node => node.className?.split(" ").includes(name)); }
  byName(name) { return this.all().find(node => node.name === name); }
  text() { return this.all().map(node => node.textContent).join(" "); }
}
const root = new Element("body");
const attack = '<img src=x onerror=alert(1)>';
const doc = sandbox.document;
doc.body = root;
doc.createElement = tag => new Element(tag);
doc.createElementNS = (_, tag) => new Element(tag);
doc.createRange = () => ({ createContextualFragment(html) {
  assert.doesNotMatch(html, /<img|<script|data-preview-path|data-jump-thread|href="javascript:/);
  return Object.assign(new Element("fragment"), { textContent: html });
}});
const calls = [];
let response = {};
sandbox.fetch = async (url, opts) => {
  calls.push({ url, method: opts.method, body: opts.body && JSON.parse(opts.body) });
  return { ok: true, json: async () => response };
};
const save = action => action();
const peer = { id: "peer_abc", slug: "atlas", state: "active", display_name: attack,
               endpoint_url: attack, public_key_fingerprint: "abc", instance_id: "inst_1" };
async function run() {
""" + checks + r"""
}
run().catch(e => { console.error(e); process.exitCode = 1; });
""")

    def test_federation_external_cards_and_markdown(self) -> None:
        css = frontend_source("css")
        self.assertRegex(css, r"\.event-fold\.remote-peer-fold\s*\{[^}]*border-left:\s*3px dashed")
        self.assertNotRegex(css, r"remote-peer-fold\[data-project-color\]\s*\{[^}]*border")
        self.run_federation_node(r"""
const roles = ["remote_peer_request", "remote_peer_notify", "remote_peer_reply", "remote_peer_sent", "worker_report"];
for (const role of roles) {
  for (const accent_color of ["", "#abcdef", "pine", "red; background:url(x)"]) {
    const m = { role, id: "msg", content: "**Schedule** " + attack + " ![x](/etc/hosts) [x](thread://thr_fake) [x](javascript:alert)",
                remote_peer: { peer_slug: attack, remote_alias: attack, exchange_id: "ex_1", accent_color, inbound_mode: "read_only" } };
    const fold = renderMessageElement({}, m).byClass("remote-peer-fold");
    assert.equal(fold.tag, "details");
    assert.equal(fold.className, "event-fold remote-peer-fold");
    assert.equal(fold.open, false);
    assert.equal(fold.dataset.projectColor || "", ["pine", "#abcdef"].includes(accent_color) ? accent_color : "");
    assert.equal(fold.byClass("remote-globe").tag, "svg");
    assert.equal(fold.byClass("remote-badge").textContent, "External");
    assert.equal(fold.byClass("remote-dir").title, role === "remote_peer_sent" ? "Outbound" : "Inbound");
    const sent = role === "remote_peer_sent";
    assert.equal(fold.byClass("event-fold-label").textContent, (sent ? "To " : "From ") + attack + "/" + attack);
    i18n.setLang("zh");
    const zh = renderMessageElement({}, m).byClass("remote-peer-fold");
    assert.equal(zh.byClass("remote-badge").textContent, "外部");
    assert.equal(zh.byClass("event-fold-label").textContent, (sent ? "发给 " : "来自 ") + attack + "/" + attack);
    i18n.setLang("en");
    assert.match(fold.byClass("md-body").text(), /<strong>Schedule<\/strong>.*&lt;img/);
    assert.match(fold.byClass("remote-exchange").text(), /Read only.*ex_1/);
    assert.ok(!fold.byClass("peer-exchange-link"));
    const grouped = groupTimelineItems([{role:"worker_report"}, m, {role:"worker_report"}], "coordinator");
    assert.equal(grouped.some(item => item.kind === "bg_group"), false);
  }
}
assert.ok(renderMessageElement({}, {role: "remote_peer_request", id: "fallback"}).byClass("remote-peer-fold"));
""")

    def test_federation_admin_forms(self) -> None:
        self.run_federation_node(r"""
renderConnectedInstances(root, {display_name: attack, public_url: attack}, [peer], [], save);
assert.ok(root.byClass("fed-peer").text().includes(attack));
assert.equal(root.byClass("fed-swatches").children.length, 17);
const submit = input => input.parentElement.parentElement.onsubmit({preventDefault(){}});
root.byName("slug_hint").value = "test";
root.byName("ttl_minutes").value = "5";
submit(root.byName("ttl_minutes"));
assert.deepEqual(calls.pop(), {url:"/api/federation/admin/invites",method:"POST",body:{slug_hint:"test",ttl_minutes:5}});
root.byName("invite").value = " single-use ";
root.byName("slug").value = "atlas";
root.byName("display_name").value = attack;
submit(root.byName("invite"));
assert.deepEqual(calls.pop().body,{invite:"single-use",slug:"atlas",display_name:attack,accent_color:""});
state.threads = [{id:"coord",role:"coordinator",project_id:"p",driver:"codex"},
                 {id:"worker",role:"worker",project_id:"p"}, {id:"else",role:"coordinator",project_id:"other"}];
const panel = new Element("div");
renderRemotePeers(panel, "p", [peer, {...peer, id:"paused",state:"paused"}], [{project_id:"other"}], save);
assert.equal(panel.byName("peer_id").children.length, 1);
assert.equal(panel.byName("thread_id").children.length, 1);
assert.equal(panel.byClass("fed-link"), undefined);
panel.byName("remote_alias").value = "docs";
panel.byName("local_alias").value = "release";
submit(panel.byName("remote_alias"));
assert.deepEqual(calls.pop().body, {project_id:"p",thread_id:"coord",peer_id:"peer_abc",local_alias:"release",
  remote_alias:"docs",direction:"bidirectional",inbound_mode:"read_only",reply_policy:"require_approval",allow_ordinary_text:false});
const reply = panel.byName("reply_policy");
reply.value = "auto_allow_replies";
reply.onchange();
submit(panel.byName("remote_alias"));
assert.equal(calls.pop().body.reply_policy, "auto_allow_replies");
const list = new Element("div");
const link = {id:"one", project_id:"p", thread_id:"coord", peer_id:peer.id, local_alias:"studio",
              remote_alias:attack, direction:"bidirectional", inbound_mode:"read_only", allow_ordinary_text:false, state:"active"};
const links = [link, {...link,id:"two",thread_id:"coord2"}, {...link,id:"three",remote_alias:"elsewhere"}];
let sync;
const update = (action, options) => { sync = options.sync; action(); };
renderRemotePeers(list, "p", [peer], links, update);
const cards = list.all().filter(node => node.className?.includes("fed-link"));
assert.equal(cards.length,3);
const toggle = cards[0].byName("allow_ordinary_text");
toggle.checked = true;
toggle.onchange();
assert.equal(toggle.checked, false);
assert.deepEqual(calls.pop(),{url:"/api/federation/admin/links/one",method:"PATCH",body:{allow_ordinary_text:true}});
sync({link:{...link,allow_ordinary_text:true}});
assert.deepEqual(cards.map(c => c.byName("allow_ordinary_text").checked),[true,true,false]);
const mode = cards[0].byName("inbound_mode");
mode.value = "standard";
mode.onchange();
assert.deepEqual(calls.pop().body, {inbound_mode:"standard"});
sync({link:{...link,inbound_mode:"standard"}});
assert.match(cards[0].text(), /High-risk/);
assert.equal(cards[1].byName("inbound_mode").value,"read_only");
configureFederation({federation_enabled:true,federation_admin:false});
await renderFederation(panel, "p");
assert.match(panel.text(), /SSO/);
configureFederation({federation_enabled:false,federation_admin:false});
await renderFederation(panel, "p");
assert.match(panel.text(), /disabled/);
assert.equal(calls.length, 0);
""")

    def test_federation_reply_policy(self) -> None:
        self.run_federation_node(r"""
state.threads = [{id:"coord", role:"coordinator", project_id:"p", driver:"codex"}];
const link = {id:"one", project_id:"p", thread_id:"coord", peer_id:peer.id, remote_alias:"docs",
              direction:"bidirectional", inbound_mode:"standard", allow_ordinary_text:false, state:"active"};
let sync;
const update = (action, options) => { sync = options.sync; action(); };
renderRemotePeers(root, "p", [peer], [link, {...link,id:"two",thread_id:"coord2"},
                  {...link,id:"old",state:"revoked_by_remote"}], update);
const [first, second, revoked] = root.all().filter(node => node.className?.includes("fed-link"));
const reply = first.byName("reply_policy");
assert.equal(reply.value, "require_approval");
assert.equal(revoked.byName("reply_policy").disabled, true);
reply.value = "auto_allow_replies";
reply.onchange();
assert.deepEqual(calls.pop(), {url:"/api/federation/admin/links/one",method:"PATCH",body:{reply_policy:"auto_allow_replies"}});
assert.equal(reply.value, "require_approval");
assert.match(first.text(), /Replies to incoming requests on this link need approval/);
sync({link:{...link,reply_policy:"auto_allow_replies"}});
assert.equal(reply.value, "auto_allow_replies");
assert.match(first.text(), /Replies to incoming requests on this link can be sent automatically/);
assert.equal(second.byName("reply_policy").value, "require_approval");
const ordinary = second.byName("allow_ordinary_text");
ordinary.checked = true;
ordinary.onchange();
assert.deepEqual(calls.pop().body, {allow_ordinary_text:true});
sync({link:{...link,id:"two",reply_policy:"require_approval",allow_ordinary_text:true}});
assert.equal(reply.value, "auto_allow_replies");
assert.match(first.text(), /sent directly.*sent automatically/);
assert.match(second.text(), /sent directly.*need approval/);
const mode = first.byName("inbound_mode");
for (const [field, value] of [[mode,"trusted"], [reply,"auto_allow_all"]]) {
  field.value = value;
  field.onchange();
  assert.deepEqual(calls.pop(), {url:"/api/federation/admin/links/one",method:"PATCH",body:{[field.name]:value}});
  assert.notEqual(field.value, value);
  sync({link:{...link,[field.name]:value}});
  assert.equal(field.value, value);
}
assert.equal(second.byName("reply_policy").value, "require_approval");

for (const lang of ["en", "zh"]) {
  i18n.setLang(lang);
  const panel = new Element("div");
  state.threads[0].driver = "agy";
  renderRemotePeers(panel, "p", [peer], [], save);
  assert.match(panel.text(), lang === "en" ? /Standard or Trusted/ : /“标准”或“受信任”/);
  const form = panel.byClass("fed-policy");
  const select = form.byName("reply_policy");
  assert.deepEqual(select.children.map(option => option.textContent), lang === "en"
    ? ["Require approval", "Allow automatically", "Auto-allow all"] : ["逐条审批", "自动放行", "全部自动放行"]);
  const mode = form.byName("inbound_mode");
  assert.equal(mode.children.at(-1).textContent, lang === "en" ? "Trusted" : "受信任（全权限）");
  mode.value = "trusted";
  mode.onchange();
  assert.match(form.text(), /run project commands and access the network|执行项目命令并访问网络/);
  select.value = "auto_allow_all";
  select.onchange();
  assert.match(form.children.at(-1).textContent, /notifications and replies.*Mandatory approvals|通知和回复.*强制审批/);
  for (const direct of [false, true]) {
    const toggle = form.byName("allow_ordinary_text");
    toggle.checked = direct;
    toggle.onchange();
    for (const auto of [false, true]) {
      select.value = auto ? "auto_allow_replies" : "require_approval";
      select.onchange();
      const help = form.children.at(-1).textContent;
      assert.match(help, direct ? /sent directly|可直接发送/ : /you initiate need approval|请求和通知需经审批/);
      assert.match(help, auto ? /sent automatically|可自动发送/ : /this link need approval|需逐条审批/);
      assert.match(help, /cannot start a new exchange or bypass mandatory approvals|不能发起新一轮通信，也不能绕过强制审批/);
    }
  }
}
assert.equal(calls.length, 0);
""")

    def test_federation_draft_identity_and_errors(self) -> None:
        self.run_federation_node(r"""
const approval = {id:"a",thread_id:"t",category:"external_message",target:"federation:peer_abc/docs",
                  preview:{fields:[{label:"Exchange ID",value:"ex_1"}]}};
assert.equal(federationDraftButton({...approval,category:"git_push"}),null);
assert.equal(federationDraftButton({...approval,target:"example",preview:null}),null);
const exchange = {id:"ex_1",peer_id:"peer_abc",approval_request_id:"a",local_thread_id:"t",payload_body:attack.repeat(250)};
response = {exchange};
const show = async (card) => {
  root.replaceChildren();
  federationDraftButton(card).onclick();
  await new Promise(resolve => setImmediate(resolve));
};
await show(approval);
assert.equal(calls.pop().url,"/api/federation/admin/exchanges/ex_1?peer_id=peer_abc");
assert.equal(root.byClass("fed-draft-text").textContent, exchange.payload_body);
response = {exchange,exchanges:[exchange]};
await show({...approval,preview:null});
assert.equal(calls.shift().url,"/api/federation/admin/exchanges?peer_id=peer_abc&approval_request_id=a");
assert.equal(root.byClass("fed-draft-text").textContent, exchange.payload_body);
await show({...approval,id:"different"});
assert.equal(root.byClass("fed-draft-text"),undefined);
assert.match(root.text(), /does not belong/);
await show({...approval,preview:{fields:[{label:"Exchange ID",value:".."}]}});
assert.match(root.text(), /no longer/);
for (const status of [403,404,0]) {
  sandbox.fetch = async () => { throw {status}; };
  await show(approval);
  assert.ok(root.text().includes(fedError({status},true)));
  assert.equal(root.byClass("fed-draft-text"),undefined);
}
""")

    def test_retention_controls_and_collapsed_tool_details(self) -> None:
        self.run_frontend_node(r"""
const { diskPolicyFromForm, renderSingleToolCardHtml, buildWorkTraceTimeline } = win.helpers;
const expected = { compact_enabled: true, compact_after_days: 9, backup_rotate_enabled: false,
  backup_keep_pre_upgrade: 0, backup_keep_daily: 5, backup_keep_weekly: 3, idle_days: 7, resolved_idle_hours: 48 };
const form = { querySelectorAll: () => Object.entries(expected).map(([name, v]) =>
  typeof v === "boolean" ? {name, type:"checkbox", checked:v} : {name, type:"number", valueAsNumber:v}) };
assert.equal(JSON.stringify(diskPolicyFromForm(form)), JSON.stringify(expected));
const summary = {name:"_collapsed", collapsed:2, bytes:400, by_name:{"<script>":2}};
const timeline = buildWorkTraceTimeline({
  tool_calls:[{id:"a"},summary,{id:"d"}],
  work_trace:["a","b","c","d"].map(tool_id => ({kind:"tool",tool_id})),
});
assert.equal(timeline[0].items.length, 3);
assert.equal(timeline[0].items[1].call, summary);
for (const [lang, title, label] of [["en","Retention","tool calls grouped"],["zh","数据留存","次工具调用"]]) {
  i18n.setLang(lang);
  assert.equal(i18n.MESSAGES[lang]["disk.retentionTitle"],title);
  const card = renderSingleToolCardHtml(summary);
  assert.ok(card.includes(label) && !card.includes("<script>"),card);
  const detail = renderSingleToolCardHtml({name:"fixture",parameters:"…truncated 12 bytes",params_sha256:"abc",compacted:true});
  assert.ok(detail.includes("SHA-256 abc") && detail.includes("…truncated 12 bytes"));
}
""")

    def test_pinned_project_shortcuts_via_node(self) -> None:
        self.run_frontend_node(r"""
let keydown, modal = false, notes = false, settings = false, runtime = false;
const clicks = [], scrolls = [];
const field = { addEventListener() {}, closest: selector => selector === "#notes-pane" ? notes : true };
sandbox.CSS = { escape: id => id };
sandbox.document.addEventListener = (type, handler) => { if (type === "keydown") keydown = handler; };
const landDialog = { id: "land-dialog", open: false };
sandbox.document.querySelector = selector => {
  if (selector === "dialog[open]") return landDialog.open ? landDialog : null;
  return selector === ".modal-backdrop:not(.hidden)" && modal;
};
sandbox.document.getElementById = id => {
  if (id === "runtime-dialog") return { open: runtime };
  if (id === "modal-terrace-settings") return { open: settings };
  if (id !== "pinned-projects-list") return field;
  return { querySelector(selector) {
    const pid = selector.split('"')[1];
    return {
      querySelector: () => ({ click: () => clicks.push(pid) }),
      scrollIntoView: opts => scrolls.push([pid, opts.block]),
    };
  }};
};
win.helpers.wireShortcutEvents();
function press(overrides = {}, handled = true, destination = null) {
  let prevented = false;
  keydown({target: field, metaKey: true, altKey: true, code: "BracketRight", key: "‘",
           preventDefault() { prevented = true; }, ...overrides});
  assert.equal(prevented, handled);
  assert.deepEqual(clicks.splice(0), destination ? [destination] : []);
  assert.deepEqual(scrolls.splice(0), destination ? [[destination, "nearest"]] : []);
}
state.activeProjectId = "other";
state.projects = [{id: "other"}, {id: "desk"}];
press({}, false);
state.svp = {project_id: "desk", thread_id: "overview"};
press({}, true, "desk");
state.activeProjectId = "desk";
press();
state.projects.unshift({id: "pine", pinned: true}, {id: "oak", pinned: true});
const left = {code: "BracketLeft", key: "“"};
const ctrl = {ctrlKey: true, metaKey: false};
press(left, true, "oak");
press({}, true, "pine");
state.activeProjectId = "oak";
press(ctrl, true, "desk");
press({...ctrl, ...left}, true, "pine");
const altGr = {...ctrl, getModifierState: name => name === "AltGraph"};
press({...altGr, code: "BracketLeft", key: "["}, false);
press({...altGr, code: "BracketRight", key: "]"}, false);
landDialog.open = true;
press({}, false);
press(ctrl, false);
landDialog.open = false;
state.activeProjectId = "other";
press({code: "", key: "["}, true, "oak");
press({code: "", key: "]"}, true, "desk");
state.pendingProjectId = "pine";
press({}, true, "oak");
for (const override of [{ctrlKey:true}, {metaKey:false}, {shiftKey:true}, {altKey:false},
                        {code:"KeyA", key:"]"}, {isComposing:true}, {defaultPrevented:true}]) {
  press(override, false);
}
modal = true; press({}, false); modal = false;
settings = true; press({}, false); settings = false;
runtime = true; press({}, false); runtime = false;
notes = true; press({}, false);
""")

    def test_desktop_swipe_surfaces_via_node(self) -> None:
        self.run_frontend_node("""
const target = (...selectors) => ({ closest: selector => selectors.includes(selector) });
for (const split of [false, true]) {
  assert.equal(desktopSwipeSurface(target(".main-pane"), split, false), "expanded");
  assert.equal(desktopSwipeSurface(target(".main-pane"), split, true), "collapsed");
  assert.equal(desktopSwipeSurface(target("#sidebar"), split, false), "sidebar");
  assert.equal(desktopSwipeSurface(target("#sidebar"), split, true), null);
  assert.equal(desktopSwipeSurface(target("#notes-pane"), split, true), split ? null : "notes");
}
const worker = target("#worker-pane", ".main-pane");
assert.equal(desktopSwipeSurface(worker, false, true), "collapsed");
assert.equal(desktopSwipeSurface(worker, true, false), null);
assert.equal(desktopSwipeSurface(worker, true, true), "worker");
""")

    def test_swipe_commit_distance_and_flick_thresholds_via_node(self) -> None:
        self.run_frontend_node(r"""
assert.equal(swipeCanCommit(84, 1000, 84), true);
assert.equal(swipeCanCommit(83, 1000, 84), false);
assert.equal(swipeCanCommit(70.4, 1000, 320 * .22), true);
assert.equal(swipeCanCommit(44, 90, 84), true);
assert.equal(swipeCanCommit(43, 90, 84), false);
assert.equal(swipeCanCommit(45, 100, 84), true);
assert.equal(swipeCanCommit(45, 101, 84), false);
assert.equal(swipeCanCommit(45, 0, 84), false);
""")

    def test_mobile_block_swipe_reply_and_ios_tap_styles_via_node(self) -> None:
        self.run_frontend_node(r"""
assert.equal(blockSwipeCanCommit(48, 1000), true);
assert.equal(blockSwipeCanCommit(47, 1000), false);
assert.equal(blockSwipeCanCommit(36, 80), true);
assert.equal(blockSwipeCanCommit(35, 70), false);
assert.equal(blockSwipeCanCommit(36, 81), false);
assert.equal(blockSwipeCanCommit(36, 0), false);

assert.equal(blockSwipeOffset(0), 0);
assert.equal(blockSwipeOffset(-15), 0);
assert.equal(Math.round(blockSwipeOffset(40) * 10) / 10, -22);
assert.equal(blockSwipeOffset(200), -56);
""")
        css = frontend_source("css")
        js = frontend_source("js")
        touch_section = css.split("@media (hover: none), (max-width: 768px) {", 1)[1].split("\n}\n", 1)[0]
        for expected in (
            ".msg-wrap.role-assistant .md-block",
            ".msg-wrap.role-user > .msg-bubble",
            "cursor: pointer;",
            "-webkit-tap-highlight-color: transparent;",
            "width: 34px;",
            "height: 34px;",
        ):
            self.assertIn(expected, touch_section)
        for selector in (
            ".md-block.block-active::before,\n.md-block.has-menu-open::before {",
            ".msg-wrap.role-user.block-active > .msg-bubble,",
            ".block-swipe-indicator {",
            '.block-swipe-indicator[data-ready="true"] {',
            ".md-body .md-block.is-swipe-dragging,",
            ".md-body .md-block.is-swipe-returning,",
            ".md-block:has(> .block-hover-bar):hover::before {",
        ):
            self.assertIn(selector, css)
        marker = css.split(".md-block:has(> .block-hover-bar)::before {", 1)[1].split("}", 1)[0]
        for token in ("position: absolute;", "pointer-events: none;", "left: -12px;", "width: 3px;"):
            self.assertIn(token, marker)
        self.assertNotIn("content:", marker)
        self.assertNotIn(":first-child:not(.bar-below):not(.bar-inside) > .block-hover-bar", css)
        self.assertIn("blockSwipeCanCommit", js)
        self.assertIn("findBlockSwipeTarget", js)
        self.assertIn("navigator.vibrate?.(10)", js)
        # Ensure zero missing i18n keys referenced by app.js.
        i18n_src = (STATIC_ROOT / "i18n.js").read_text(encoding="utf-8")
        en_block = i18n_src.split("en: {", 1)[1].split("\n    zh: {", 1)[0]
        zh_block = i18n_src.split("\n    zh: {", 1)[1]
        en_keys = set(re.findall(r'"([a-zA-Z0-9_.-]+)"\s*:', en_block))
        zh_keys = set(re.findall(r'"([a-zA-Z0-9_.-]+)"\s*:', zh_block))
        used_keys = set(re.findall(r'\btr\(\s*"([a-zA-Z0-9_.-]+)"', js))
        self.assertEqual(used_keys - en_keys, set(), f"Missing EN i18n keys: {sorted(used_keys - en_keys)}")
        self.assertEqual(used_keys - zh_keys, set(), f"Missing ZH i18n keys: {sorted(used_keys - zh_keys)}")

    def test_effort_context_ring_and_git_bar_helpers_via_node(self) -> None:
        self.run_frontend_node(r"""
state.catalog = {
  drivers: [
    {
      id: "claude",
      efforts: ["low", "medium", "high", "xhigh", "max"],
      models: [
        { id: "", label: "CLI default", efforts: ["low", "medium", "high", "xhigh", "max"] },
        { id: "opus", label: "Claude Opus 4.6", efforts: ["low", "medium", "high", "max"] },
        { id: "sonnet", label: "Claude Sonnet 4.6", efforts: ["low", "medium", "high", "max"] },
        { id: "haiku", label: "Claude Haiku 4.5", efforts: [] },
        { id: "haiku-legacy", label: "Claude Haiku 4.5", efforts: [] },
      ],
    },
    {
      id: "codex",
      efforts: ["low", "medium", "high", "xhigh", "max", "ultra"],
      models: [
        { id: "", label: "CLI default", efforts: ["low", "medium", "high", "xhigh", "max", "ultra"] },
        { id: "gpt-5.4-pro", label: "GPT-5.4 Pro", efforts: ["low", "medium", "high", "xhigh", "max", "ultra"], default_effort: "low" },
        { id: "gpt-5.4", label: "GPT-5.4", efforts: ["low", "medium", "high", "xhigh", "max"], default_effort: "medium" },
        { id: "o3", label: "o3", efforts: ["low", "medium", "high"] },
      ],
    },
    { id: "pi", efforts: ["minimal", "low", "medium", "high", "xhigh", "max"] },
    {
      id: "agy",
      efforts: ["low", "medium", "high", "xhigh", "max"],
      models: [
        { id: "", label: "CLI default", efforts: ["low", "medium", "high", "xhigh", "max"] },
        {
          id: "gemini-2.5-pro-high",
          label: "Gemini 2.5 Pro",
          efforts: ["low", "medium", "high", "xhigh"],
          default_effort: "high",
          effort_models: {
            low: "gemini-2.5-pro-low",
            medium: "gemini-2.5-pro-medium",
            high: "gemini-2.5-pro-high",
            xhigh: "gemini-2.5-pro-xhigh",
          },
        },
        {
          id: "gemini-2.5-flash-high",
          label: "Gemini 2.5 Flash",
          efforts: ["low", "medium", "high"],
          default_effort: "high",
          effort_models: {
            low: "gemini-2.5-flash-low",
            medium: "gemini-2.5-flash-medium",
            high: "gemini-2.5-flash-high",
          },
        },
        { id: "gemini-2.5-router", label: "Router (Auto)", efforts: [] },
        {
          id: "claude-opus-4-6-high",
          label: "Claude Opus 4.6",
          efforts: ["low", "medium", "high"],
          default_effort: "high",
          effort_models: {
            low: "claude-opus-4-6-low",
            medium: "claude-opus-4-6-medium",
            high: "claude-opus-4-6-high",
          },
        },
      ],
    },
    {
      id: "agy-claude",
      efforts: [],
      models: [],
    },
    { id: "custom-no-effort", efforts: [] },
  ],
};
assert.deepEqual(supportedEffortsForDriver("agy"), ["low", "medium", "high", "xhigh", "max"]);
assert.deepEqual(supportedEffortsForDriver("codex"), ["low", "medium", "high", "xhigh", "max", "ultra"]);
assert.deepEqual(supportedEffortsForDriver("claude"), ["low", "medium", "high", "xhigh", "max"]);
assert.deepEqual(supportedEffortsForDriver("pi"), ["minimal", "low", "medium", "high", "xhigh", "max"]);
assert.deepEqual(supportedEffortsForDriver("custom-no-effort"), []);
state.efforts = { fallbackdrv: ["low", "high"] };
assert.deepEqual(supportedEffortsForDriver("fallbackdrv"), ["low", "high"]);

// Per-model effort lookup and agy grouped variant resolution.
assert.deepEqual(supportedEffortsForModel("agy", "gemini-2.5-pro-xhigh"), ["low", "medium", "high", "xhigh"]);
assert.deepEqual(supportedEffortsForModel("agy", "gemini-2.5-flash-high"), ["low", "medium", "high"]);
assert.deepEqual(supportedEffortsForModel("agy", "gemini-2.5-router"), []);
assert.deepEqual(supportedEffortsForModel("agy", ""), ["low", "medium", "high", "xhigh", "max"]);
assert.deepEqual(supportedEffortsForModel("agy", "custom-agy"), ["low", "medium", "high", "xhigh", "max"]);
assert.deepEqual(supportedEffortsForModel("codex", "gpt-5.4-pro"), ["low", "medium", "high", "xhigh", "max", "ultra"]);
assert.deepEqual(supportedEffortsForModel("codex", "gpt-5.4"), ["low", "medium", "high", "xhigh", "max"]);
assert.deepEqual(supportedEffortsForModel("claude", "haiku-legacy"), []);

const proMatch = findCatalogModel("agy", "gemini-2.5-pro-xhigh");
assert.equal(proMatch.model.id, "gemini-2.5-pro-high");
assert.equal(proMatch.variantEffort, "xhigh");

// Switching models resolves grouped variants & clamps/clears incompatible efforts.
const plain = (v) => JSON.parse(JSON.stringify(v));
assert.deepEqual(
  plain(resolveModelSelection("agy", "gemini-2.5-flash-high", { driver: "agy", model: "gemini-2.5-pro-xhigh", effort: "" })),
  { driver: "agy", model: "gemini-2.5-flash-high", effort: "" },
);
assert.deepEqual(
  plain(resolveModelSelection("agy", "gemini-2.5-flash-high", { driver: "agy", model: "gemini-2.5-pro-low", effort: "" })),
  { driver: "agy", model: "gemini-2.5-flash-low", effort: "" },
);
assert.deepEqual(
  plain(resolveModelSelection("codex", "gpt-5.4", { driver: "codex", model: "gpt-5.4-pro", effort: "ultra" })),
  { driver: "codex", model: "gpt-5.4", effort: "max" },
);
assert.deepEqual(
  plain(resolveModelSelection("codex", "o3", { driver: "codex", model: "gpt-5.4-pro", effort: "ultra" })),
  { driver: "codex", model: "o3", effort: "high" },
);
assert.deepEqual(
  plain(resolveModelSelection("agy", "gemini-2.5-router", { driver: "agy", model: "", effort: "high" })),
  { driver: "agy", model: "gemini-2.5-router", effort: "" },
);

// composerRuntime resolves draft driver/model/effort overrides for running threads (codex & claude).
const runningThread = { id: "t-run", driver: "custom-no-effort", model: "base", effort: "", status: "running" };
assert.equal(usesDraftRuntime(runningThread), true);
assert.deepEqual(plain(composerRuntime(runningThread)), {
  driver: "custom-no-effort", model: "base", effort: "", effortSet: false,
});
state.composerOptionsByThread["t-run"] = { driver: "codex", model: "gpt-5.4-pro", effort: "ultra", effortSet: true };
assert.deepEqual(plain(composerRuntime(runningThread)), {
  driver: "codex", model: "gpt-5.4-pro", effort: "ultra", effortSet: true,
});
// Switching draft runtime to a driver that doesn't support an effort clears incompatible effort.
state.composerOptionsByThread["t-run"] = { driver: "custom-no-effort", model: "base", effort: "max", effortSet: true };
assert.deepEqual(plain(composerRuntime(runningThread)), {
  driver: "custom-no-effort", model: "base", effort: "", effortSet: true,
});
// Switching draft runtime to claude exposes claude effort tiers and honors explicit default ("") override.
const claudeThread = { id: "t-cld", driver: "agy", model: "gemini-2.5-pro-high", effort: "high", status: "running" };
state.composerOptionsByThread["t-cld"] = { driver: "claude", model: "opus", effort: "", effortSet: true };
assert.deepEqual(plain(composerRuntime(claudeThread)), {
  driver: "claude", model: "opus", effort: "", effortSet: true,
});
delete state.composerOptionsByThread["t-run"];
delete state.composerOptionsByThread["t-cld"];

// populateEffortSelect populates per-model options, clamps incompatible values, and hides unsupported models.
const fieldClasses = new Set();
const selectEl = {
  innerHTML: "",
  options: [],
  appendChild(opt) { this.options.push(opt); },
  closest() {
    return {
      classList: {
        add(c) { fieldClasses.add(c); },
        remove(c) { fieldClasses.delete(c); },
      },
    };
  },
};
populateEffortSelect(selectEl, "codex", "ultra", "gpt-5.4-pro");
assert.equal(fieldClasses.has("hidden"), false);
assert.deepEqual(selectEl.options.map((o) => o.value), ["", "low", "medium", "high", "xhigh", "max", "ultra"]);
assert.equal(selectEl.options.find((o) => o.selected).value, "ultra");

selectEl.options = [];
populateEffortSelect(selectEl, "codex", "ultra", "gpt-5.4");
assert.equal(fieldClasses.has("hidden"), false);
assert.deepEqual(selectEl.options.map((o) => o.value), ["", "low", "medium", "high", "xhigh", "max"]);
assert.equal(selectEl.options.find((o) => o.selected).value, "max");

selectEl.options = [];
populateEffortSelect(selectEl, "agy", "xhigh", "gemini-2.5-pro-high");
assert.equal(fieldClasses.has("hidden"), false);
assert.deepEqual(selectEl.options.map((o) => o.value), ["low", "medium", "high", "xhigh"]);
assert.equal(selectEl.options.find((o) => o.selected).value, "xhigh");

selectEl.options = [];
populateEffortSelect(selectEl, "agy", "xhigh", "gemini-2.5-router");
assert.equal(fieldClasses.has("hidden"), true);
assert.equal(selectEl.options.length, 0);

selectEl.options = [];
populateEffortSelect(selectEl, "claude", "max", "opus");
assert.equal(fieldClasses.has("hidden"), false);
assert.equal(selectEl.options.find((o) => o.selected).value, "max");

selectEl.options = [];
populateEffortSelect(selectEl, "custom-no-effort", "high");
assert.equal(fieldClasses.has("hidden"), true);
assert.equal(selectEl.options.length, 0);

// disableWhenEmpty keeps the field visible in Project Settings / Create Project grids and disables with Default ("").
selectEl.options = [];
selectEl.disabled = false;
populateEffortSelect(selectEl, "agy", "xhigh", "gemini-2.5-router", { disableWhenEmpty: true });
assert.equal(fieldClasses.has("hidden"), false);
assert.equal(selectEl.disabled, true);
assert.deepEqual(selectEl.options.map((o) => o.value), [""]);
assert.equal(selectEl.options[0].selected, true);

selectEl.options = [];
populateEffortSelect(selectEl, "", "high", "", { disableWhenEmpty: true });
assert.equal(fieldClasses.has("hidden"), false);
assert.equal(selectEl.disabled, true);
assert.deepEqual(selectEl.options.map((o) => o.value), [""]);

selectEl.options = [];
populateEffortSelect(selectEl, "codex", "ultra", "gpt-5.4-pro", { disableWhenEmpty: true });
assert.equal(fieldClasses.has("hidden"), false);
assert.equal(selectEl.disabled, false);
assert.deepEqual(selectEl.options.map((o) => o.value), ["", "low", "medium", "high", "xhigh", "max", "ultra"]);
assert.equal(selectEl.options.find((o) => o.selected).value, "ultra");

// resolveProjectRuntimeSelection maps grouped agy base+effort to variant ID, clears disabled effort, and clamps stale effort.
assert.deepEqual(
  plain(resolveProjectRuntimeSelection({ value: "agy" }, { value: "gemini-2.5-pro-high" }, { value: "xhigh", disabled: false })),
  { driver: "agy", model: "gemini-2.5-pro-xhigh", effort: "" },
);
assert.deepEqual(
  plain(resolveProjectRuntimeSelection({ value: "codex" }, { value: "gpt-5.4-pro" }, { value: "ultra", disabled: false })),
  { driver: "codex", model: "gpt-5.4-pro", effort: "ultra" },
);
assert.deepEqual(
  plain(resolveProjectRuntimeSelection({ value: "codex" }, { value: "gpt-5.4" }, { value: "ultra", disabled: false })),
  { driver: "codex", model: "gpt-5.4", effort: "max" },
);
assert.deepEqual(
  plain(resolveProjectRuntimeSelection({ value: "agy" }, { value: "gemini-2.5-router" }, { value: "high", disabled: true })),
  { driver: "agy", model: "gemini-2.5-router", effort: "" },
);

// formatRuntimeTriggerLabel omits Default effort, formats catalog labels (stripping redundant driver prefix), and supports Ultra in EN/ZH.
assert.deepEqual(plain(formatRuntimeTriggerLabel("agy", "gemini-2.5-pro-xhigh", "")), {
  modelName: "Gemini 2.5 Pro", activeEffort: "xhigh", effortLabel: "XHigh", label: "Agy · Gemini 2.5 Pro · XHigh",
});
assert.deepEqual(plain(formatRuntimeTriggerLabel("agy", "gemini-2.5-pro-high", "low")), {
  modelName: "Gemini 2.5 Pro", activeEffort: "low", effortLabel: "Low", label: "Agy · Gemini 2.5 Pro · Low",
});
assert.deepEqual(plain(formatRuntimeTriggerLabel("agy", "claude-opus-4-6-high", "")), {
  modelName: "Claude Opus 4.6", activeEffort: "high", effortLabel: "High", label: "Agy · Claude Opus 4.6 · High",
});
assert.deepEqual(plain(formatRuntimeTriggerLabel("agy", "gemini-2.5-router", "high")), {
  modelName: "Router (Auto)", activeEffort: "", effortLabel: "", label: "Agy · Router (Auto)",
});
assert.deepEqual(plain(formatRuntimeTriggerLabel("claude", "opus", "")), {
  modelName: "Opus 4.6", activeEffort: "", effortLabel: "", label: "Claude · Opus 4.6",
});
assert.deepEqual(plain(formatRuntimeTriggerLabel("claude", "opus", "high")), {
  modelName: "Opus 4.6", activeEffort: "high", effortLabel: "High", label: "Claude · Opus 4.6 · High",
});
assert.deepEqual(plain(formatRuntimeTriggerLabel("claude", "sonnet", "")), {
  modelName: "Sonnet 4.6", activeEffort: "", effortLabel: "", label: "Claude · Sonnet 4.6",
});
assert.deepEqual(plain(formatRuntimeTriggerLabel("claude", "haiku", "")), {
  modelName: "Haiku 4.5", activeEffort: "", effortLabel: "", label: "Claude · Haiku 4.5",
});
assert.deepEqual(plain(formatRuntimeTriggerLabel("claude", "", "")), {
  modelName: "CLI default", activeEffort: "", effortLabel: "", label: "Claude · CLI default",
});
assert.deepEqual(plain(formatRuntimeTriggerLabel("custom-no-effort", "base", "high")), {
  modelName: "base", activeEffort: "", effortLabel: "", label: "custom-no-effort · base",
});
i18n.setLang("zh");
assert.deepEqual(plain(formatRuntimeTriggerLabel("agy", "gemini-2.5-pro-xhigh", "")), {
  modelName: "Gemini 2.5 Pro", activeEffort: "xhigh", effortLabel: "XHigh", label: "Agy · Gemini 2.5 Pro · XHigh",
});
assert.deepEqual(plain(formatRuntimeTriggerLabel("claude", "", "")), {
  modelName: "CLI 默认模型", activeEffort: "", effortLabel: "", label: "Claude · CLI 默认模型",
});
assert.deepEqual(plain(formatRuntimeTriggerLabel("codex", "gpt-5.4-pro", "ultra")), {
  modelName: "GPT-5.4 Pro", activeEffort: "ultra", effortLabel: "Ultra", label: "Codex · GPT-5.4 Pro · Ultra",
});
i18n.setLang("en");

assert.equal(estimateContextWindow("agy", "gemini-2.5-pro-high"), 1000000);
assert.equal(estimateContextWindow("codex", "gpt-5.4"), 1000000);
assert.equal(estimateContextWindow("claude", "claude-opus-4-6"), 1000000);
assert.equal(estimateContextWindow("claude", "sonnet"), 200000);
assert.equal(estimateContextWindow("claude", ""), 200000);
assert.equal(estimateContextWindow("pi", "kimi-coding/k3.1-pro"), 1000000);
assert.equal(estimateContextWindow("pi", "kimi-coding/k3-256k"), 262144);
assert.equal(estimateContextWindow("pi", "kimi-coding/kimi-for-coding-highspeed"), 262144);
assert.equal(estimateContextWindow("pi", "moonshotai/kimi-k2.6"), 262144);
assert.equal(estimateContextWindow("pi", "openrouter/moonshotai/kimi-k3"), 1000000);
state.catalog.drivers.find(d => d.id === "pi").models = [{id: "test/large", context_window: 512000}];
assert.equal(contextRingMetrics({driver: "pi", model: "test/large", context_tokens: 250000}).total, 512000);
assert.equal(contextRingMetrics({driver: "pi", model: "test/large", context_tokens: 250000, context_window: 1048576}).total, 1048576);
assert.equal(fmtCompactTokens(0), "0");
assert.equal(fmtCompactTokens(42000), "42k");
assert.equal(fmtCompactTokens(200000), "200k");
assert.equal(fmtCompactTokens(1000000), "1M");

const low = contextRingMetrics({ id: "t1", driver: "claude", model: "sonnet", context_tokens: 42000, context_window: 200000 });
assert.equal(low.pct, 21);
assert.equal(low.tier, "normal");
assert.ok(low.offset < 37.699 && low.offset > 0);

const fallback = contextRingMetrics({ id: "t2", driver: "claude", model: "sonnet", context_tokens: 150000, context_window: 200000 });
assert.equal(fallback.pct, 75);
assert.equal(fallback.level, "recommend");
assert.equal(fallback.tier, "danger");
assert.equal(contextRingMetrics({context_tokens: 749, context_window: 1000}).level, "warn");
assert.equal(contextRingMetrics({pressure: "warn", context_tokens: 600, context_window: 1000}).tier, "warn");
assert.equal(contextRingMetrics({context_pressure: {level:"recommend"}, context_tokens: 500, context_window: 1000}).tier, "danger");
assert.equal(contextRingMetrics({context_tokens: 899, context_window: 1000}).level, "recommend");

assert.equal(contextRingMetrics({context_tokens: 900, context_window: 1000}).tier, "danger");
assert.equal(contextRingMetrics({context_tokens: 750, context_window: 1000, context_pressure:{level:"recommend"}}).tier, "danger");
assert.equal(contextRingMetrics({context_tokens: 600, context_window: 1000, context_pressure:{level:"ok"}}).tier, "normal");
const danger = contextRingMetrics({ id: "t3", context_pressure: {level:"critical"}, driver: "claude", model: "sonnet", context_tokens: 185000, context_window: 200000 });
assert.equal(danger.pct, 93);
assert.equal(danger.tier, "danger");
""")

    def test_usage_controls_are_in_their_section_headers(self) -> None:
        html = (STATIC_ROOT / "index.html").read_text(encoding="utf-8")
        modal = html.split('<section id="settings-usage"', 1)[1]
        sections = re.findall(r'<section aria-labelledby="(usage-[^"]+-title)">(.*?)</section>', modal, re.S)
        self.assertEqual([name for name, _ in sections], ["usage-quota-title", "usage-ledger-title"])

        quotas, ledger = (section for _, section in sections)
        quota_header = quotas.split("</header>", 1)[0]
        ledger_header = ledger.split("</header>", 1)[0]
        self.assertRegex(quota_header, r'(?s)<header\b.*id="usage-quota-title".*?</h3>\s*<button id="btn-usage-refresh"')
        self.assertRegex(ledger_header, r'(?s)<header\b.*id="usage-ledger-title".*?</h3>\s*<div class="usage-windows"')
        self.assertEqual(re.findall(r'data-usage-window="([^"]+)"', ledger_header), ["today", "7d", "30d", "all"])
        self.assertNotIn("usage-toolbar", modal)

    def test_usage_efficiency_via_node(self) -> None:
        self.run_frontend_node(r"""
i18n.setLang("en");
assert.equal(renderUsageEfficiency(null), "");
const workers = { resolved: 0, done: 0, failed: 0, cancelled: 0, active: 3 };
const empty = renderUsageEfficiency({ workers, total_tokens: 0, by_model: [] });
assert.equal((empty.match(/<dd>—<\/dd>/g) || []).length, 3);
assert.match(empty, /No turns in this range/);
assert.doesNotMatch(empty, /NaN|Infinity|<table/);
const data = {
  workers: { ...workers, resolved: 1, done: 2, failed: 1, completion_rate: 0.75, avg_tokens_per_completed_worker: 1200 },
  total_tokens: 4000, waste_ratio: 0.125,
  by_model: [
    { driver: "pi", model: "<img src=x>", completed_turns: 4, failed_turns: 1, pass_rate: 0.8,
      total_tokens: 4000, avg_tokens_per_turn: 800, wasted_tokens: 500 },
    { driver: "<driver>", model: "", completed_turns: 0, failed_turns: 0, total_tokens: 0 },
  ],
};
const en = renderUsageEfficiency(data);
assert.match(en, /Efficiency &amp; Outcomes/);
assert.match(en, /75%.*3 \/ 4.*12.5%.*1,200/);
assert.match(en, /Pi · &lt;img src=x&gt;[\s\S]+80%[\s\S]+800[\s\S]+500/);
assert.match(en, /&lt;driver&gt; · CLI default/);
assert.doesNotMatch(en, /<img|<driver>|NaN|undefined/);
const noWorkerTokens = renderUsageEfficiency({
  ...data, workers: { ...data.workers, avg_tokens_per_completed_worker: 0 },
});
assert.match(noWorkerTokens, /<dd>12.5%<\/dd>.*<dd>—<\/dd><\/div><\/dl>/);
assert.match(noWorkerTokens, /CLI default<\/th>\s*(?:<td>—<\/td>\s*){3}<\/tr>/);
i18n.setLang("zh");
const zh = renderUsageEfficiency(data);
assert.match(zh, /效能与产出[\s\S]+工作线程完成率[\s\S]+通过率/);
assert.match(zh, /CLI 默认模型/);
""")

    def test_usage_window_duration_and_meter_labels_via_node(self) -> None:
        self.run_frontend_node(r"""
i18n.setLang("en");
assert.equal(formatUsageWindow(10080), "7d window");
assert.equal(formatUsageWindow(1440), "1d window");
assert.equal(formatUsageWindow(300), "5h window");
assert.equal(formatUsageWindow(60), "1h window");
assert.equal(formatUsageWindow(45), "45m window");
assert.equal(formatUsageWindow(90), "90m window");
assert.equal(formatUsageWindow(0), "");
assert.equal(formatUsageWindow(null), "");
assert.equal(usageMeterLabel({ driver: "codex" }, { meter: "primary", window_minutes: 10080 }, 0), "7d window");
assert.equal(usageMeterLabel({ driver: "codex" }, { meter: "primary", window_minutes: 0 }, 0), "Primary");
assert.equal(usageMeterLabel({ driver: "codex" }, { meter: "secondary", window_minutes: 0 }, 1), "Secondary");
assert.equal(usageMeterLabel({ driver: "agy" }, { meter: "bucket", group: "gemini", window_minutes: 10080 }, 0), "Gemini · 7d window");
assert.equal(usageMeterLabel({ driver: "agy" }, { meter: "bucket", group: "gemini", window_minutes: 300 }, 1), "Gemini · 5h window");
assert.equal(usageMeterLabel({ driver: "agy" }, { meter: "bucket", group: "claude_gpt", window_minutes: 10080 }, 2), "Claude & GPT · 7d window");
assert.equal(usageMeterLabel({ driver: "agy" }, { meter: "bucket", window_minutes: 0 }, 1), "Quota 2");

const enHtml = renderUsageQuotas([
  {
    driver: "agy",
    status: "ok",
    meters: [
      { meter: "bucket", group: "gemini", window_minutes: 10080, remaining_percent: 73.6 },
      { meter: "bucket", group: "claude_gpt", window_minutes: 10080, remaining_percent: 0 },
    ],
  },
  {
    driver: "codex",
    status: "ok",
    meters: [{ meter: "primary", window_minutes: 10080, remaining_percent: 23 }],
  },
]);
assert.match(enHtml, /Gemini · 7d window/);
assert.match(enHtml, /Claude &amp; GPT · 7d window/);
assert.match(enHtml, /0% remaining/);
assert.doesNotMatch(enHtml, /10,080/);
assert.equal(usageMeterLabel({ driver: "claude" }, { meter: "seven_day_sonnet", window_minutes: 10080 }, 0), "Sonnet · 7d window");
const claudeStates = renderUsageQuotas([
  { driver: "claude", status: "pending", refreshing: true, meters: [] },
  { driver: "claude", status: "ok", source: "headless_cli", meters: [
    { meter: "seven_day_opus", remaining_percent: 100, window_minutes: 10080, resets_at: "2026-12-01T17:00:00Z" },
  ] },
  { driver: "claude", status: "unavailable", reason: "claude_cli_version", meters: [] },
]);
assert.match(claudeStates, /data-driver="claude"[^>]*>[\s\S]+Checking…/);
assert.match(claudeStates, /Opus · 7d window[\s\S]+value="0"[\s\S]+datetime="2026-12-01T17:00:00Z"/);
assert.match(claudeStates, /Automatic quota checks require Claude Code 2\.1\+/);
const providerStates = renderUsageQuotas([
  { driver: "agy", status: "pending", refreshing: true, meters: [] },
  { driver: "claude", status: "unavailable", reason: "no_claude_snapshot", meters: [] },
  { driver: "codex", status: "ok", meters: [{ meter: "primary", remaining_percent: 91, resets_at: "2026-12-01T00:00:00Z" }] },
]);
assert.match(providerStates, /data-driver="agy"[\s\S]+Checking…/);
assert.match(providerStates, /data-driver="claude"[\s\S]+Run a Claude turn/);
assert.match(providerStates, /data-driver="codex"[\s\S]+value="9"[\s\S]+datetime="2026-12-01T00:00:00Z"/);

i18n.setLang("zh");
assert.equal(formatUsageWindow(10080), "7 天周期");
assert.equal(formatUsageWindow(1440), "1 天周期");
assert.equal(formatUsageWindow(300), "5 小时周期");
assert.equal(formatUsageWindow(60), "1 小时周期");
assert.equal(formatUsageWindow(45), "45 分钟周期");
assert.equal(formatUsageWindow(90), "90 分钟周期");
assert.equal(usageMeterLabel({ driver: "codex" }, { meter: "primary", window_minutes: 10080 }, 0), "7 天周期");
assert.equal(usageMeterLabel({ driver: "agy" }, { meter: "bucket", group: "gemini", window_minutes: 10080 }, 0), "Gemini · 7 天周期");
assert.equal(usageMeterLabel({ driver: "agy" }, { meter: "bucket", group: "gemini", window_minutes: 300 }, 1), "Gemini · 5 小时周期");
assert.equal(usageMeterLabel({ driver: "agy" }, { meter: "bucket", group: "claude_gpt", window_minutes: 10080 }, 2), "Claude & GPT · 7 天周期");
assert.equal(usageMeterLabel({ driver: "agy" }, { meter: "bucket", window_minutes: 0 }, 1), "限额 2");

const zhHtml = renderUsageQuotas([
  {
    driver: "codex",
    status: "ok",
    meters: [{ meter: "primary", window_minutes: 10080, remaining_percent: 23 }],
  },
]);
assert.match(zhHtml, /7 天周期/);
assert.doesNotMatch(zhHtml, /10,080/);
""")

    def test_usage_pi_kimi_quota_via_node(self) -> None:
        self.run_frontend_node(r"""
const pi = { driver: "pi", source: "kimi_coding_api", status: "ok", meters: [
  { meter: "limit_5h", group: "kimi", window_minutes: 300, remaining_percent: 99 },
  { meter: "limit_month_code", group: "kimi_code", remaining_percent: 78 },
  { meter: "limit_month_total", group: "kimi_total", remaining_percent: 42 },
  { meter: "unknown-provider-field", group: "unknown-provider-field", remaining_percent: 0 },
] };
for (const [lang, labels, signIn] of [
  ["en", ["Kimi · 5h", "Kimi Code · Monthly", "Kimi Total · Monthly"], "Sign in to Kimi in Pi CLI"],
  ["zh", ["Kimi · 5 小时", "Kimi 编程 · 月度", "Kimi 总计 · 月度"], "请在 Pi CLI 中登录 Kimi"],
]) {
  i18n.setLang(lang);
  const html = renderUsageQuotas([pi]);
  for (const label of ["<h4>Pi · Kimi</h4>", ...labels]) assert.ok(html.includes(label), label);
  assert.doesNotMatch(html, /unknown-provider-field|NaN|undefined/);
  const auth = renderUsageQuotas([{ driver: "pi", reason: "auth_required", status: "unavailable", meters: [] }]);
  assert.ok(auth.includes("<h4>Pi</h4>") && auth.includes(signIn));
  assert.match(renderUsageQuotas([{ ...pi, source: "" }]), /<h4>Pi<\/h4>/);
}
""")

    def test_usage_pi_deepseek_and_combined_via_node(self) -> None:
        self.run_frontend_node(r"""
const pi = { driver: "pi", source: "deepseek_api", status: "ok", meters: [], balances: [
  { provider: "deepseek", currency: "CNY", amount: 41.79 },
  { provider: "deepseek", currency: "USD", amount: 0 },
  { provider: "unknown-private", currency: "CNY", amount: 123 },
  { provider: "deepseek", currency: "<invalid>", amount: 123 },
  { provider: "deepseek", currency: "USD", amount: Infinity },
] };
for (const [lang, locale, balance, monthly, signIn] of [
  ["en", "en", "DeepSeek balance", "Kimi Code · Monthly", "Sign in to DeepSeek in Pi CLI"],
  ["zh", "zh-CN", "DeepSeek 余额", "Kimi 编程 · 月度", "请在 Pi CLI 中登录 DeepSeek"],
]) {
  i18n.setLang(lang);
  const only = renderUsageQuotas([pi]);
  assert.ok(only.includes("<h4>Pi · DeepSeek</h4>"));
  const combined = renderUsageQuotas([{ ...pi, source: "pi_providers",
    meters: [{ meter: "limit_month_code", group: "kimi_code", remaining_percent: 58 }] }]);
  assert.ok(combined.includes("<h4>Pi · Kimi / DeepSeek</h4>") && combined.includes(monthly));
  for (const html of [only, combined]) {
    assert.ok(html.includes(balance));
    for (const { currency, amount } of pi.balances.slice(0, 2)) {
      assert.ok(html.includes(amount.toLocaleString(locale, { style: "currency", currency })));
    }
    assert.doesNotMatch(html, /123|unknown-private|invalid|NaN|Infinity|undefined/);
  }
  const auth = renderUsageQuotas([{ ...pi, balances: [], status: "unavailable", reason: "auth_required" }]);
  assert.ok(auth.includes(signIn) && auth.includes("<h4>Pi</h4>"));
}
""")

    def test_usage_per_provider_chip_via_node(self) -> None:
        self.run_frontend_node(r"""
for (const [lang, label, error] of [["en", "Per provider", "Unavailable"], ["zh", "按服务商计费", "不可用"]]) {
  i18n.setLang(lang);
  const chip = reason => renderUsageQuotas([{ driver: "pi", status: "unavailable", reason, meters: [] }]);
  assert.ok(chip("multi_provider").includes('<span class="usage-chip">' + label + '</span>'));
  assert.ok(!chip("multi_provider").includes(error));
  for (const reason of ["command_failed", "not_logged_in"]) {
    assert.ok(chip(reason).includes('<span class="usage-chip">' + error + '</span>'));
  }
}
""")

    def test_usage_reset_countdown_via_node(self) -> None:
        self.run_frontend_node(r"""
const now = Date.parse("2026-11-26T17:00:00Z");
const minute = 60000;
const hour = 60 * minute;
const day = 24 * hour;
const cases = [
  [5 * day + 8 * hour, "Resets in 5d 8h", "5天 8小时后重置"],
  [day, "Resets in 1d", "1天后重置"],
  [3 * hour + 42 * minute, "Resets in 3h 42m", "3小时 42分后重置"],
  [hour, "Resets in 1h", "1小时后重置"],
  [45 * minute + 59e3, "Resets in 45m", "45分钟后重置"],
  [minute, "Resets in 1m", "1分钟后重置"],
  [minute - 1, "Resets soon", "即将重置"],
  [0, "Reset due", "已到重置时间"],
  [-minute, "Reset due", "已到重置时间"],
];
function htmlFor(resets_at) {
  return renderUsageQuotas([{ driver: "agy", status: "ok", meters: [
    { group: "claude_gpt", remaining_percent: 100, resets_at },
  ] }], now);
}
for (const [offset, en, zh] of cases) {
  const iso = new Date(now + offset).toISOString();
  for (const [lang, text] of [["en", en], ["zh", zh]]) {
    i18n.setLang(lang);
    const html = htmlFor(iso);
    assert.ok(html.includes(text), html);
    assert.ok(html.includes('datetime="' + iso + '"'), html);
    assert.match(html, /<time [^>]*title="[^"]*2026[^"]*"[^>]*>[^<]+<\/time>/);
  }
}
for (const reset of [undefined, null, "", "invalid-date"]) {
  const html = htmlFor(reset);
  assert.match(html, /剩余 100%/);
  assert.doesNotMatch(html, /<time|usage-cycle-tick|Invalid Date|NaN/);
}
""")

    def test_usage_meter_pacing_via_node(self) -> None:
        self.run_frontend_node(r"""
const now = Date.parse("2026-11-26T17:00:00Z");
const minute = 60000;
const meter = { window_minutes: 100, used_percent: 40, remaining_percent: 60 };
const pacing = (overrides, remaining) => usageMeterPacing({ ...meter, ...overrides }, remaining);
for (const [used_percent, pace] of [
  [15, "under"], [15.1, "on"], [20, "on"], [24.9, "on"], [25, "ahead"],
]) {
  const data = pacing({ used_percent }, 80 * minute);
  assert.equal(data.used, used_percent);
  assert.equal(data.cycle, 20);
  assert.equal(data.pace, pace);
}
assert.equal(pacing({}, 100 * minute).cycle, 0);
assert.ok(pacing({}, 1).cycle < 100 && pacing({}, 1).cycle > 99.99);
for (const remaining of [NaN, Infinity, -1, 0, 100 * minute + 1]) {
  assert.equal(pacing({}, remaining).cycle, null);
  assert.equal(pacing({}, remaining).pace, "");
}
for (const window_minutes of [undefined, 0, -1, Infinity]) {
  assert.equal(pacing({ window_minutes }, minute).cycle, null);
}
assert.equal(pacing({ used_percent: -10 }, minute).used, 0);
assert.equal(pacing({ used_percent: 120 }, minute).used, 100);
assert.equal(pacing({ used_percent: null, remaining_percent: 80 }, minute).used, 20);
assert.equal(pacing({ used_percent: null, remaining_percent: 130 }, minute).used, 0);
assert.equal(pacing({ used_percent: null, remaining_percent: -10 }, minute).used, 100);
assert.equal(pacing({ used_percent: 0, remaining_percent: 80 }, minute).used, 0);
assert.equal(pacing({ used_percent: undefined, remaining_percent: null }, minute).used, null);

function htmlFor(used_percent, remainingMinutes) {
  return renderUsageQuotas([{ driver: "codex", status: "ok", meters: [
    {
      meter: "primary", window_minutes: 100, used_percent,
      resets_at: new Date(now + remainingMinutes * minute).toISOString(),
    },
  ] }], now);
}
for (const [lang, used, remaining, elapsed, ...labels] of [
  ["en", "20% used", "80% remaining", "Cycle elapsed 20%", "Under pace", "On pace", "Ahead of pace"],
  ["zh", "已用 20%", "剩余 80%", "周期已过 20%", "时间靠前", "节奏同步", "用量靠前"],
]) {
  i18n.setLang(lang);
  const html = htmlFor(20, 80);
  assert.ok(html.includes(used), html);
  assert.ok(html.includes(remaining), html);
  assert.ok(html.includes('title="' + elapsed + '"'), html);
  assert.match(html, /<progress max="100" value="20"/);
  assert.match(html, /--usage-cycle:\s*20%/);
  for (const [index, value] of [15, 20, 25].entries()) {
    assert.ok(htmlFor(value, 80).includes(labels[index]));
  }
  for (const remainingMinutes of [0, 101]) {
    const invalid = htmlFor(20, remainingMinutes);
    assert.ok(invalid.includes(remaining), invalid);
    assert.doesNotMatch(invalid, /usage-cycle-tick|usage-meter-pace|NaN/);
  }
}
""")

    def test_usage_ledger_partial_failure_keeps_quotas_visible_via_node(self) -> None:
        self.run_frontend_node(r"""
function makeEl(id, initialClasses = [], dataset = {}) {
  const classes = new Set(initialClasses);
  const attrs = {};
  const listeners = {};
  return {
    id,
    dataset,
    textContent: "",
    innerHTML: "",
    classList: {
      toggle(name, force) {
        const next = force === undefined ? !classes.has(name) : Boolean(force);
        if (next) classes.add(name); else classes.delete(name);
        return next;
      },
      contains(name) { return classes.has(name); },
      add(name) { classes.add(name); },
      remove(name) { classes.delete(name); },
    },
    setAttribute(name, value) { attrs[name] = String(value); },
    getAttribute(name) { return attrs[name] ?? null; },
    addEventListener(type, fn) { (listeners[type] ||= []).push(fn); },
    click() { for (const fn of (listeners.click || [])) fn(); },
    focus() {},
    querySelector() { return { focus() {} }; },
    querySelectorAll() { return []; },
  };
}

const windowButtons = ["today", "7d", "30d", "all"].map((w) => makeEl(`btn-win-${w}`, [], { usageWindow: w }));
const elements = new Map([
  ["settings-usage", makeEl("settings-usage")],
  ["usage-status", makeEl("usage-status", ["sr-only"])],
  ["usage-ledger-status", makeEl("usage-ledger-status", ["sr-only"])],
  ["usage-quotas", makeEl("usage-quotas", ["hidden"])],
  ["usage-ledger", makeEl("usage-ledger", ["hidden"])],
  ["usage-totals", makeEl("usage-totals")],
  ["usage-efficiency", makeEl("usage-efficiency")],
  ["usage-by-driver", makeEl("usage-by-driver")],
  ["usage-by-model", makeEl("usage-by-model")],
  ["usage-by-project", makeEl("usage-by-project")],
  ["btn-usage-refresh", makeEl("btn-usage-refresh")],
]);

const prevGetById = sandbox.document.getElementById;
const prevQueryAll = sandbox.document.querySelectorAll;
const prevAbort = sandbox.AbortController;
sandbox.document.getElementById = (id) => elements.get(id) || null;
sandbox.document.querySelectorAll = (sel) => sel === "[data-usage-window]" ? windowButtons : [];
sandbox.AbortController = AbortController;

(async () => {
  try {
    i18n.setLang("en");
    const responses = [
      {
        window: "7d",
        generated_at: "2026-12-03T15:20:00Z",
        ledger: null,
        ledger_error: "timeout",
        quotas: [{ driver: "codex", status: "ok", meters: [{ meter: "primary", remaining_percent: 75 }] }],
      },
      {
        window: "today",
        generated_at: "2026-12-03T15:21:00Z",
        efficiency: {
          workers: { resolved: 0, done: 0, failed: 0, cancelled: 0 },
          total_tokens: 160, waste_ratio: 0.25, by_model: [],
        },
        ledger: {
          totals: {
            turns: 3, turns_with_usage: 3, input_tokens: 120, output_tokens: 40,
            cache_read_tokens: 0, cache_creation_tokens: 0, thinking_tokens: 0,
            reported_cost_usd: 0.25, telemetry_coverage: 1,
          },
          by_driver: [], by_model: [], by_project: [],
        },
        quotas: [{ driver: "codex", status: "ok", meters: [{ meter: "primary", remaining_percent: 74 }] }],
      },
      {
        window: "all",
        generated_at: "2026-12-03T15:22:00Z",
        ledger: null,
        ledger_error: "unavailable",
        quotas: [{ driver: "codex", status: "ok", meters: [{ meter: "primary", remaining_percent: 70 }] }],
      },
    ];
    const requestedUrls = [];
    const controller = win.createTerraceUsage({
      tr: i18n.t,
      i18n,
      apiJson: async (url) => {
        requestedUrls.push(url);
        return responses.shift();
      },
    });
    controller.wireEvents();

    // 1. Initial open returns quotas + ledger timeout -> quotas render, ledger stays hidden with timeout status.
    controller.open();
    await new Promise((r) => setTimeout(r, 0));
    assert.equal(requestedUrls[0], "/api/usage?window=7d&refresh_quota=0");
    assert.equal(elements.get("usage-quotas").classList.contains("hidden"), false);
    assert.match(elements.get("usage-quotas").innerHTML, /Codex[\s\S]+75% remaining/);
    assert.equal(elements.get("usage-ledger").classList.contains("hidden"), true);
    assert.equal(elements.get("usage-status").classList.contains("sr-only"), true);
    assert.equal(elements.get("usage-ledger-status").classList.contains("sr-only"), false);
    assert.equal(elements.get("usage-ledger-status").textContent, "Ledger query timed out.");

    // Language switch updates both quotas and ledger error without crashing on null ledger.
    i18n.setLang("zh");
    controller.refreshLanguage();
    assert.equal(elements.get("usage-ledger-status").textContent, "账本查询超时。");
    assert.match(elements.get("usage-quotas").innerHTML, /剩余 75%/);
    i18n.setLang("en");
    controller.refreshLanguage();

    // 2. Switching to today succeeds -> ledger appears and status clears.
    windowButtons[0].click();
    await new Promise((r) => setTimeout(r, 0));
    assert.equal(requestedUrls[1], "/api/usage?window=today&refresh_quota=0");
    assert.equal(elements.get("usage-ledger").classList.contains("hidden"), false);
    assert.match(elements.get("usage-totals").innerHTML, /<dd>3<\/dd>/);
    assert.match(elements.get("usage-efficiency").innerHTML, /25%/);
    assert.equal(elements.get("usage-ledger-status").classList.contains("sr-only"), true);
    assert.equal(windowButtons[0].getAttribute("aria-pressed"), "true");

    // 3. Switching to all returns ledger_error="unavailable" -> quotas refresh, previous today ledger stays visible, status explains error.
    windowButtons[3].click();
    await new Promise((r) => setTimeout(r, 0));
    assert.equal(requestedUrls[2], "/api/usage?window=all&refresh_quota=0");
    assert.match(elements.get("usage-quotas").innerHTML, /70% remaining/);
    assert.equal(elements.get("usage-ledger").classList.contains("hidden"), false);
    assert.equal(windowButtons[0].getAttribute("aria-pressed"), "true");
    assert.equal(elements.get("usage-ledger-status").classList.contains("sr-only"), false);
    assert.equal(elements.get("usage-ledger-status").textContent, "Could not load ledger.");
    i18n.setLang("zh");
    controller.refreshLanguage();
    assert.equal(elements.get("usage-ledger-status").textContent, "无法加载账本。");
    assert.match(elements.get("usage-efficiency").innerHTML, /效能与产出[\s\S]+25%/);

    controller.close();
  } finally {
    sandbox.document.getElementById = prevGetById;
    sandbox.document.querySelectorAll = prevQueryAll;
    sandbox.AbortController = prevAbort;
  }
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
""")

    def test_diff_review_anchors_number_old_and_new_lines(self) -> None:
        self.run_frontend_node(r"""
const rows = parseReviewDiff([
  "### Committed changes",
  String.raw`diff --git "a/old\040\346\226\207.txt" "b/new\040\346\226\207.txt"`,
  String.raw`--- "a/old\040\346\226\207.txt"`,
  String.raw`+++ "b/new\040\346\226\207.txt"`,
  "@@ -11,2 +22,3 @@ function marker",
  " context",
  "--- old code",
  "+++ replacement",
  "+inserted",
  "\\ No newline at end of file",
  "",
  "### Uncommitted changes",
  "diff --git a/a b/a",
  "--- /dev/null",
  "+++ b/a",
  "@@ -0,0 +1 @@",
  "+fresh",
  "",
  "### Untracked files",
  "+ other",
].join("\n"));
const anchors = rows.filter(({ path }) => path);
assert.deepEqual(Array.from(anchors, ({ path, number, lineText }) => [path, number, lineText]), [
  ["new 文.txt", 22, " context"],
  ["old 文.txt", 12, "--- old code"],
  ["new 文.txt", 23, "+++ replacement"],
  ["new 文.txt", 24, "+inserted"],
  ["a", 1, "+fresh"],
]);
assert.equal(new Set(anchors.map(({ key }) => key)).size, anchors.length);
i18n.setLang("en");
const batch = formatDiffReview([
  { anchor: anchors[1], text: "Explain why this was removed." },
  { anchor: anchors[2], text: "Keep the public call site working." },
]);
assert.equal(batch, [
  "Please address the following review comments.",
  "",
  "### 1. `old 文.txt:12`",
  "> `@@ -11,2 +22,3 @@ function marker`",
  "> `--- old code`",
  "",
  "Explain why this was removed.",
  "",
  "### 2. `new 文.txt:23`",
  "> `@@ -11,2 +22,3 @@ function marker`",
  "> `+++ replacement`",
  "",
  "Keep the public call site working.",
].join("\n"));
i18n.setLang("zh");
assert.match(formatDiffReview([{ anchor: anchors[4], text: "测试" }]), /^请处理以下审阅意见。/);
""")

    def test_worker_handoff_banner_via_node(self) -> None:
        self.run_frontend_node(r"""
i18n.setLang("en");
const elements = new Map();
const pane = { el(id) {
  if (!elements.has(id)) {
    const classes = new Set();
    elements.set(id, {
      dataset: {}, replaceChildren() {}, setAttribute(k, v) { this[k] = v; },
      classList: {
        toggle(k, on) { if (on) classes.add(k); else classes.delete(k); },
        remove(k) { classes.delete(k); }, contains(k) { return classes.has(k); },
      },
    });
  }
  return elements.get(id);
}};
const hidden = id => pane.el(id).classList.contains("hidden");
const canResolve = thread => filterSlashCommands(parseSlashCommand("/resolve"), { thread, threads: [thread] })
  .some(command => command.name === "resolve");
for (const [owner, label] of [["coordinator", "Routed to Coordinator"], ["sibling", "Waiting on sibling"]]) {
  const thread = { id: "w", role: "worker", status: "done", pending_request: {
    id: "req_x", kind: "clarification", owner, status: "pending", question: "Check fixture",
  }};
  win.helpers.renderAttention(pane, thread);
  assert.equal(pane.el("attention-kind").textContent, label);
  assert.equal(pane.el("attention-banner")["aria-label"], label);
  assert.ok(pane.el("attention-banner").classList.contains("is-routed"));
  assert.ok(hidden("attention-reply") && !hidden("attention-dismiss"));
  thread.status = "error";
  win.helpers.renderAttention(pane, thread);
  assert.ok(!hidden("attention-dismiss") && canResolve(thread));
  assert.ok(!canResolve({ ...thread, is_running: true }));
  assert.ok(!canResolve({ ...thread, pending_request: { ...thread.pending_request, owner: "user", approval: { decision: "" } } }));
  win.helpers.renderAttention(pane, { ...thread, is_running: true });
  assert.ok(hidden("attention-dismiss"));
  thread.pending_request.status = "answering";
  win.helpers.renderAttention(pane, thread);
  assert.ok(!hidden("attention-banner") && !hidden("attention-dismiss"));
  assert.ok(canResolve(thread));
}
""")

    def test_compact_handoff_titles(self) -> None:
        self.run_frontend_node(r"""
sandbox.document.createElement = tag => ({ tag, dataset: {}, children: [], classList: {add() {}},
  appendChild(node) { this.children.push(node); }, querySelectorAll() { return []; } });
const pane = { activeThreadId: "thread" };
for (const [lang, manual, idle, unit, before] of [
  ["en", "Session compacted", "Auto-compacted while idle", "tokens summary", "142k tokens before"],
  ["zh", "会话已压缩", "空闲自动压缩", "tokens 摘要", "压缩前 142k tokens"],
]) {
  i18n.setLang(lang);
  for (const [trigger, title] of [[undefined, manual], ["auto_idle", idle]]) {
    for (const [used, content, suffix] of [
      [142000, "abcd摘要".repeat(600), "142k → ~1.8k " + unit],
      [142000, "", before],
      [0, "a".repeat(2600), "~650 " + unit],
      [undefined, "x", "~1 " + unit],
      [undefined, "   ", ""],
      [0, "", ""],
    ]) {
      const usage = trigger || used !== undefined ? { trigger, context_tokens_before: used } : undefined;
      const msg = { role: "handoff", id: "summary", status: "done", created_at: "2025-01-01T12:00:00Z", content, usage };
      const html = win.helpers.renderMessageElement(pane, msg).children[0].innerHTML;
      assert.ok(html.includes("<span>" + title + (suffix ? " · " + suffix : "") + "</span>"));
      assert.doesNotMatch(html, /→ 0|~0/);
    }
  }
}
""")

    def test_compact_handoff_card(self) -> None:
        self.run_frontend_node(r"""
sandbox.document.createElement = tag => ({ tag, dataset: {}, children: [], classList: {add() {}},
  appendChild(node) { this.children.push(node); }, querySelectorAll() { return []; } });
const pane = { activeThreadId: "thread" };
const msg = { role: "handoff", id: "summary", status: "done", content: "**Keep this**",
  created_at: "2025-01-01T12:00:00Z", usage: { context_tokens_before: 142000 } };
i18n.setLang("en");
const card = win.helpers.renderMessageElement(pane, msg).children[0];
assert.equal(card.tag, "details");
assert.equal(card.open, false);
assert.match(card.innerHTML, /Session compacted · 142k → ~4 tokens summary/);
assert.match(card.innerHTML, /<strong>Keep this<\/strong>/);
i18n.setLang("zh");
pane.messageSearch = { id: msg.id, threadId: "thread" };
const match = win.helpers.renderMessageElement(pane, msg).children[0];
assert.equal(match.open, true);
assert.match(match.innerHTML, /会话已压缩 · 142k → ~4 tokens 摘要/);
const thread = { id: "thread", role: "worker", status: "idle" };
state.threads = [thread];
sandbox.document.getElementById = () => ({ appendChild() {} });
sandbox.setTimeout = () => {};
const calls = [];
sandbox.fetch = async (url, opts) => {
  calls.push([url, opts.method, JSON.parse(opts.body).focus]);
  return { ok: true, json: async () => ({ ok: true }) };
};
const query = parseSlashCommand("/compact  keep paths  ");
const [command] = filterSlashCommands(query, { thread, threads: [thread] });
command.run(query.argument, pane).then(ok => {
  assert.ok(ok);
  assert.deepEqual(calls, [["/api/threads/thread/compact", "POST", "keep paths"]]);
}).catch(err => { console.error(err); process.exitCode = 1; });
""")

    def test_slash_command_parsing_and_context_filter_via_node(self) -> None:
        self.run_frontend_node(r"""
const coordinator = { role: "coordinator", status: "idle" };
const worker = { role: "worker", status: "idle", workspace_mode: "worktree", branch_name: "topic" };
const resolved = { ...worker, status: "resolved" };
const done = { ...worker, status: "done" };
const waiting = { ...done, status: "waiting_user" };
const blocked = { ...done, pending_request: { owner: "sibling", status: "pending" } };
const names = (value, thread = coordinator, isGit = true, threads = [thread]) =>
  Array.from(filterSlashCommands(parseSlashCommand(value), { thread, isGit, threads }), command => command.name);

assert.equal(JSON.stringify(parseSlashCommand("/")), '{"token":"","argument":""}');
assert.equal(JSON.stringify(parseSlashCommand("/NEW\t Ship release  ")), '{"token":"new","argument":"Ship release"}');
assert.equal(parseSlashCommand("/file /tmp/foo.txt").argument, "/tmp/foo.txt");
for (const draft of ["", " /theme", "//", "/tmp/foo.txt", "/new/a", "/file a\nb", "/theme\n", "/theme\r", "/new a\u2028b"]) {
  assert.equal(parseSlashCommand(draft), null, draft);
  assert.deepEqual(names(draft), []);
}
assert.deepEqual(names("/compact"), ["compact"]);
assert.deepEqual(names("/compact key paths"), ["compact"]);
assert.deepEqual(names("/compact", { ...worker, is_running: true }), []);
assert.deepEqual(names("/compact", { ...worker, worktree_cleaned: true }), []);
assert.deepEqual(names("/ is the filesystem root"), []);
assert.deepEqual(names("/lang extra text"), []);
assert.deepEqual(names("/TH"), ["theme"]);
assert.deepEqual(names("/theme system"), ["theme"]);
assert.deepEqual(names("/theme light"), ["theme"]);
assert.deepEqual(names("/theme dark"), ["theme"]);
assert.deepEqual(names("/usa"), ["usage"]);
assert.deepEqual(names("/usage extra text"), []);
assert.deepEqual(names("/fi notes and plans.md"), ["file"]);
assert.deepEqual(names("/search transcript keywords"), ["search"]);
assert.deepEqual(names("/new "), ["new"]);
assert.deepEqual(names("/re"), ["reset", "read"]);
assert.deepEqual(names("/re", worker, true, [done]), ["reset", "resolve", "resolve-done", "read"]);
assert.deepEqual(names("/resolve", coordinator, true, [done]), []);
assert.deepEqual(names("/resolve-", coordinator, true, [done]), ["resolve-done"]);
assert.deepEqual(names("/resolve-", coordinator, true, [blocked, waiting]), []);
assert.deepEqual(names("/resolve", blocked, true, [blocked]), ["resolve"]);
assert.deepEqual(names("/resolve", { ...blocked, is_running: true }), []);
for (const owner of ["user", "sibling", "coordinator"]) {
  assert.deepEqual(names("/resolve", { ...waiting, pending_request: { owner, status: "answering" } }), ["resolve"]);
}
assert.deepEqual(names("/resolve", { ...waiting, pending_request: { approval: { decision: "" } } }), []);
assert.deepEqual(names("/reopen", { ...resolved, worktree_cleaned: true }), []);
assert.deepEqual(names("/re", resolved), ["reset", "reopen", "read"]);
assert.deepEqual(names("/stop", { ...coordinator, is_running: true }), ["stop"]);
assert.deepEqual(names("/stop", { ...worker, status: "running" }), ["stop"]);
assert.deepEqual(names("/stop"), []);
assert.deepEqual(names("/commit", coordinator), []);
assert.deepEqual(names("/commit", resolved), []);
assert.deepEqual(names("/commit", { ...worker, workspace_mode: "shared" }), []);
assert.deepEqual(names("/merge", { ...worker, branch_name: "" }), []);
assert.deepEqual(names("/merge", worker, false), []);
assert.deepEqual(names("/merge", worker), ["merge"]);
assert.deepEqual(names("/", null), []);
assert.deepEqual(names("/", { ...worker, status: "running" }, true, [done]), [
  "new", "jump", "search", "stop", "reset", "resolve", "resolve-done", "export", "read",
  "project", "settings", "file", "diff", "commit", "merge", "memory", "library", "notes", "model", "usage", "theme", "lang",
]);
""")

    def test_deferred_send_restores_only_the_current_submit_position(self) -> None:
        self.run_frontend_node(r"""
const box = { scrollTop: 400, scrollHeight: 1000, clientHeight: 600 };
const old = { historyBeforeSend: { stick: false, position: { top: 200 } } };
const current = { historyBeforeSend: { stick: false, position: { top: 100 } } };
const pane = {
  root: { hidden: false }, activeThreadId: "thread", pendingMessageSend: current,
  stickToBottom: true, lastMessageScrollTop: 400,
  el: id => id === "messages-container" ? box : { classList: { toggle() {} } },
};
restoreDeferredUnread(pane, old);
assert.equal(pane.pendingMessageSend, current);
assert.equal(box.scrollTop, 400);
restoreDeferredUnread(pane, current);
assert.equal(pane.pendingMessageSend, null);
assert.equal(box.scrollTop, 100);
assert.equal(pane.stickToBottom, false);
""")

    def test_scrolled_unread_arrivals_respect_active_send_and_visibility(self) -> None:
        self.run_frontend_node(r"""
const thread = { id: "thread", status: "running", last_read_message_id: "read" };
const reply = { id: "streaming", role: "assistant", status: "streaming" };
const box = { scrollTop: 0, scrollHeight: 2000, clientHeight: 600 };
sandbox.document.getElementById = id => {
  assert.equal(id, "messages-container");
  return box;
};
const pane = { root: { hidden: false }, activeThreadId: thread.id, el: sandbox.document.getElementById,
  lastMessageScrollTop: 0, messageJumpTarget: null };
conversationPanes.coordinator = pane;
state.threads = [thread];
state.messagesByThread[thread.id] = [{ id: "read", role: "assistant" }, reply];

for (const [pending, hidden, expected] of [
  [true, false, false], // An active send is about to jump to its reply.
  [false, false, true], // A queued send leaves the scroll position alone.
  [true, true, true],   // A hidden tab cannot read its reply.
]) {
  pane.stickToBottom = false;
  pane.pendingMessageSend = pending ? { suppressUnread: true } : null;
  sandbox.document.hidden = hidden;
  delete state.readDividerByThread[thread.id];
  assert.equal(pinUnreadArrival(thread.id, reply), expected, JSON.stringify({ pending, hidden }));
  assert.equal(state.readDividerByThread[thread.id]?.messageId, expected ? reply.id : undefined);
}
""")

    def test_unread_arrival_distinguishes_transcript_reflow_from_scroll_input(self) -> None:
        self.run_frontend_node(r"""
const thread = { id: "thread", status: "running", last_read_message_id: "read" };
const reply = { id: "streaming", role: "assistant", status: "streaming" };
const box = { scrollTop: 1015, scrollHeight: 1900, clientHeight: 600, querySelector: () => null };
const pane = {
  root: { hidden: false }, activeThreadId: thread.id, messageJumpTarget: null,
  el: id => id === "messages-container" ? box : { classList: { toggle() {} } },
};
conversationPanes.coordinator = pane;
state.threads = [thread];
state.messagesByThread[thread.id] = [{ id: "read", role: "assistant" }, reply];

for (const [scrollHeight, userScrolled] of [
  [1900, false], // The transcript grew after clamping.
  [1700, false], // The scrollport returned to its previous size after clamping.
  [1900, true],  // A real scroll overlapped transcript growth.
]) {
  box.scrollHeight = scrollHeight;
  pane.stickToBottom = true;
  pane.lastMessageScrollTop = 1100;
  pane.messageScrollInputUntil = userScrolled ? performance.now() + 500 : 0;
  delete state.readDividerByThread[thread.id];
  assert.equal(pinUnreadArrival(thread.id, reply), userScrolled);
  assert.equal(pane.stickToBottom, !userScrolled);
  assert.equal(state.readDividerByThread[thread.id]?.messageId, userScrolled ? reply.id : undefined);
}
""")

    def test_automatic_unread_counts_visible_messages_from_boundary(self) -> None:
        self.run_frontend_node(r"""
const previous = {id: "read", role: "user", content: "Before the boundary"};
const first = {id: "first", role: "assistant", status: "done", content: "One"};
const report = {id: "report", role: "worker_report", content: "Background"};
const checkin = {id: "tool", role: "assistant", status: "done", content: " ", tool_calls_count: 1};
const progress = {...checkin, work_trace: [{kind: "commentary", text: "I found the draft."}]};
const another = {id: "report2", role: "worker_report", content: "Background again"};
const second = {id: "second", role: "coordinator", content: "Two"};
const streaming = {id: "stream", role: "assistant", status: "streaming", content: ""};
const boundary = {messageId: first.id};
const fixture = [previous, first, report, checkin, another];
const shows = (rows, divider = boundary) => shouldShowReadDivider(divider, rows, "coordinator");
assert.equal(shows(fixture), false);
assert.equal(shows([previous, first, report, progress, second]), true);
assert.equal(shows([...fixture, second, streaming]), false);
assert.equal(shows([...fixture, second, {...streaming, content: "Three"}]), true);
assert.equal(shows([...fixture, second, {id: "user", role: "user", content: "Three"}]), true);
assert.equal(shows([previous, first], { ...boundary, hold: true }), true);
assert.equal(shows([previous, first], { ...boundary, manual: true }), true);
assert.equal(shows([previous], { ...boundary, manual: true }), false);
state.readDividerByThread.thread = { ...boundary };
const rows = [...fixture, second];
advanceSuppressedReadDivider({id: "thread", last_read_message_id: first.id}, rows);
assert.equal(state.readDividerByThread.thread.messageId, report.id);
advanceSuppressedReadDivider({id: "thread", last_read_message_id: second.id}, rows);
assert.equal(state.readDividerByThread.thread, undefined);
state.readDividerByThread.thread = { ...boundary, shown: true };
advanceSuppressedReadDivider({id: "thread", last_read_message_id: second.id}, rows);
assert.equal(state.readDividerByThread.thread.messageId, first.id);
""")

    def test_choice_answer_only_collapses_into_its_visible_completed_card(self) -> None:
        self.run_frontend_node(r"""
const source = {id: "ask", thread_id: "report", role: "assistant", content: "Choose a format"};
const request = {thread_id: source.thread_id, id: "format", source_message_id: source.id,
  status: "completed", resolution_summary: "Table", choice: {answer: {answered_at: "2026-01-01T12:00:00.100000Z"}}};
const user = {id: "reply", thread_id: source.thread_id, role: "user", content: "Table",
  created_at: "2026-01-01T12:00:00.120000Z"};
const answer = {...user, choice_request_id: request.id};
const legacy = {...user, hidden_context: '[Choice answer]\n{"request_id":"format"}'};
const other = {...source, id: "other"};
const manual = createOptimisticUserMessage(source.thread_id, {content: user.content});
const steer = createOptimisticUserMessage(source.thread_id, {content: user.content, choiceRequestId: request.id});
assert.equal(optimisticMatchesServerMessage(manual, answer), false);
assert.equal(optimisticMatchesServerMessage(steer, user), false);
assert.equal(optimisticMatchesServerMessage(steer, answer), true);
const ids = (rows, boundary) => groupTimelineItems(rows, "coordinator", boundary)
  .map(entry => entry.item?.m.id || entry.kind).join(",");
rememberChoice({...request, status: "pending"});
assert.equal(ids([source, answer]), "ask,reply");
rememberChoice(request);
assert.equal(ids([source, other, answer]), "ask,other");
// A native steer split can move the original streaming source after the answer.
const live = {...source, status: "streaming"};
const anchors = new Map();
const split = groupTimelineItems([other, answer, live], "coordinator", undefined, undefined, anchors);
assert.equal(split.map(entry => entry.item.m.id).join(","), "other,ask");
assert.equal(anchors.get(request.id), answer.id);
assert.equal(ids([other, legacy, live]), "other,reply,ask");
assert.equal(ids([answer, {...live, remote_peer: {}}]), "reply,ask");
assert.equal(ids([source, steer, manual]), "ask," + manual.id);
assert.equal(ids([{...answer, has_hidden_context: true, content: "Approval approved."}]), "reply");
assert.equal(ids([answer]), "reply");
assert.equal(ids([legacy]), "reply");
assert.equal(ids([source, legacy]), "ask");
assert.equal(ids([source, legacy, other], legacy.id), "ask,unread_divider,other");
assert.equal(ids([source, other, legacy]), "ask,other,reply");
for (const row of [user, {...answer, content: "Chart"}, {...answer, attachments: [{}]},
    {...legacy, choice_request_id: "unknown"}, {...legacy, attachments: [{}]},
    {...legacy, hidden_context: "[Choice answer]\ninvalid"}, {...legacy, content: "Chart"},
    {...legacy, created_at: "2026-01-01T12:00:00.099999Z"},
    {...legacy, created_at: "2026-01-01T12:00:06.000000Z"}]) {
  assert.equal(ids([source, row]), "ask,reply");
}
rememberChoice({...request, status: "dismissed", resolution_summary: "Superseded by user message"});
assert.equal(ids([source, user]), "ask,reply");
assert.equal(ids([source, answer]), "ask,reply");
""")

    def test_interrupted_stubs_do_not_count_or_break_timeline_groups(self) -> None:
        self.run_frontend_node(r"""
const threadId = "thr_coord";
const interrupted = {id: "empty", thread_id: threadId, role: "assistant", status: "interrupted", content: " \n"};
const tools = {...interrupted, id: "tools", tool_calls: [{name: "read_file", status: "done"}],
  work_trace: [{kind: "commentary", text: "Looking up the file"}]};
const stop = {...interrupted, id: "stop", content: "*[Turn stopped by user]*"};
const partial = {...stop, id: "partial", content: "A partial reply.\n\n*[Turn stopped by user]*"};
const attachment = {...interrupted, id: "attachment", attachments: [{id: "att_example"}]};
const approval = {...interrupted, id: "approval"};
const silent = {...interrupted, id: "silent"};
rememberApproval({id: "req_example", thread_id: threadId, source_message_id: approval.id});
rememberApproval({id: "req_silent", thread_id: threadId, source_message_id: silent.id,
  decision: "approved", decision_source: "project_policy"});
const dispatch = {...interrupted, id: "dispatch", dispatched_threads: [{id: "thr_worker1"}]};
const error = {...tools, id: "error", status: "error"};
const streaming = {...interrupted, id: "streaming", status: "streaming"};
const report = id => ({id, role: "worker_report", content: "Background report"});
const hidden = [interrupted, tools, stop, silent];
const entries = groupTimelineItems([report("r1"), ...hidden, report("r2"),
  partial, attachment, approval, dispatch, error, streaming], "coordinator");
assert.equal(entries[0].kind, "bg_group");
assert.equal(entries[0].items.map(({m}) => m.id).join(","), "r1,r2");
assert.equal(entries.slice(1).map(({item}) => item.m.id).join(","), "partial,attachment,approval,dispatch,error,streaming");
assert.equal(groupTimelineItems([dispatch], "worker").length, 0);
assert.equal(groupTimelineItems(hidden, "coordinator", interrupted.id).length, 0);
const withDivider = groupTimelineItems([...hidden, partial], "coordinator", interrupted.id);
assert.equal(withDivider.map(entry => entry.item?.m.id || entry.kind).join(","), "unread_divider,partial");
assert.equal(withDivider[0].beforeMessageId, partial.id);
assert.equal(shouldShowReadDivider({messageId: tools.id, manual: true}, hidden, "coordinator"), false);
assert.equal(shouldShowReadDivider({messageId: tools.id}, [...hidden, partial, attachment], "coordinator"), false);
assert.equal(shouldShowReadDivider({messageId: tools.id}, [...hidden, partial, attachment, dispatch], "coordinator"), true);
""")

    def test_project_switcher_order_helpers_via_node(self) -> None:
        self.run_frontend_node(r"""
const original = ["a", "b", "c", "d"].map(id => ({ id }));
const ids = projects => projects.map(project => project.id).join("");
assert.equal(ids(moveProject(original, "b", "a")), "bacd");
assert.equal(ids(moveProject(original, "b", "c", true)), "acbd");
assert.equal(ids(moveProject(original, "a", "d", true)), "bcda");
assert.equal(ids(moveProject(original, "d", "a")), "dabc");
assert.equal(ids(moveProject(original, "d", "a", true)), "adbc");
assert.equal(ids(original), "abcd");
assert.equal(moveProject(original, "a", "b"), original);
assert.equal(moveProject(original, "a", "a", true), original);
assert.equal(moveProject(original, "a", "missing"), original);
const optimistic = moveProject(original, "a", "c", true);
const pending = { previous: original, optimistic };
assert.equal(settleProjectOrder(optimistic, pending, {failed: true}), original);
assert.equal(settleProjectOrder(optimistic, pending), optimistic);
assert.equal(settleProjectOrder(optimistic, pending, {projects: null}), optimistic);
const server = [original[3], ...optimistic.slice(0, 3)];
assert.equal(settleProjectOrder(optimistic, pending, {projects: server}), server);
assert.equal(settleProjectOrder(server, pending, {failed: true}), server);
""")

    def test_project_runtime_apply_all_via_node(self) -> None:
        self.run_frontend_node(r"""
const fields = {};
for (const name of ["dialog", "choice", "scope", "title", "counts", "targets", "cancel", "apply", "set-default", "default-option"]) {
  fields["runtime-" + name] = { classList: { toggle(_, hide) { this.hidden = hide; } } };
}
const dialog = fields["runtime-dialog"];
dialog.showModal = () => {};
dialog.addEventListener = (_, fn) => { dialog.closed = fn; };
fields["runtime-targets"].replaceChildren = (...items) => { fields.items = items; };
sandbox.document.getElementById = id => fields[id];
const target = { id: "p", name: "<Sample>", updated_at: "v1" };
const preview = { changed: [target], skipped: [], unchanged: 1 };
state.activeProjectId = "p";
state.projectPageOpen = true;
state.projectPageTab = "settings";
state.catalog.drivers = [{ id: "sample", models: [{ id: "quartz", efforts: ["high"] }] }];
fields["btn-pp-worker-apply-all"] = {};
for (const [key, value] of Object.entries({driver: "sample", model: "quartz", effort: "high"})) {
  fields["pp-worker-" + key] = { value, selectedOptions: [{textContent: value}] };
}
const calls = [];
sandbox.fetch = async (url, opts) => {
  calls.push(JSON.parse(opts.body));
  return { ok: true, json: async () => preview };
};
const settle = () => new Promise(resolve => setImmediate(resolve));
(async () => {
  i18n.setLang("en");
  const pending = applyRuntimeToAllProjects("worker");
  await applyRuntimeToAllProjects("worker");
  await settle();
  assert.deepEqual(calls, [{ role: "worker", driver: "sample", model: "quartz", effort: "high" }]);
  assert.equal(fields.items[0].textContent, "<Sample>");
  assert.equal(fields["runtime-apply"].classList.hidden, false);
  dialog.closed();
  await pending;
  assert.equal(calls.length, 1, "cancelling sends no write");

  i18n.setLang("zh");
  const skipped = confirmRuntimeDefaults("worker", "Sample", {changed: [], skipped: [target], unchanged: 1});
  assert.equal(fields["runtime-apply"].classList.hidden, true);
  assert.match(fields["runtime-scope"].textContent, /保持不变/);
  assert.equal(fields.items[0].textContent, target.name);
  dialog.returnValue = "apply";
  dialog.closed();
  assert.equal(await skipped, false);
  assert.equal(fields["runtime-default-option"].classList.hidden, true);

  const savedOnly = confirmRuntimeDefaults("worker", "Sample", {...preview, saved_only: true});
  assert.equal(fields["runtime-default-option"].classList.hidden, true);
  assert.equal(fields["runtime-set-default"].disabled, true);
  assert.equal(fields["runtime-apply"].disabled, false);
  assert.match(fields["runtime-scope"].textContent, /现有项目/);
  dialog.returnValue = "apply";
  dialog.closed();
  assert.deepEqual(JSON.parse(JSON.stringify(await savedOnly)), {confirmed: [target], set_default: false});
  const onlyDefault = confirmRuntimeDefaults("worker", "Sample", {changed: [], skipped: [], unchanged: 2});
  assert.equal(fields["runtime-set-default"].checked, false);
  assert.equal(fields["runtime-apply"].disabled, true);
  fields["runtime-set-default"].checked = true;
  fields["runtime-set-default"].onchange();
  assert.equal(fields["runtime-apply"].disabled, false);
  dialog.returnValue = "apply";
  dialog.closed();
  assert.deepEqual(JSON.parse(JSON.stringify(await onlyDefault)), {confirmed: [], set_default: true});
  const plain = confirmRuntimeDefaults("worker", "Sample", preview);
  assert.equal(fields["runtime-set-default"].checked, false, "opt-in is reset for every preview");
  dialog.returnValue = "apply";
  dialog.closed();
  assert.deepEqual(JSON.parse(JSON.stringify(await plain)), {confirmed: [target], set_default: false});
  const p = { updated_at: "v1", worker_model: "before", coordinator_model: "stable" };
  acceptProjectPickerSettings(p, {updated_at: "v2", worker_model: "after"});
  acceptProjectPickerSettings(p, {updated_at: "v1", worker_model: "stale"});
  assert.equal(p.worker_model, "after");
  assert.equal(p.coordinator_model, "stable");
})().catch(err => { console.error(err); process.exitCode = 1; });
""")

    def test_project_create_label_and_submit_guard_via_node(self) -> None:
        html = (STATIC_ROOT / "index.html").read_text(encoding="utf-8")
        project_form = html.split('<form id="project-form"', 1)[1].split("</form>", 1)[0]
        self.assertIn('<button type="submit" class="btn btn-primary btn-sm" data-i18n="project.create">Create Project</button>', project_form)
        settings_form = html.split('<form id="pp-settings-form"', 1)[1].split("</form>", 1)[0]
        self.assertIn('data-i18n="project.save"', settings_form, "editing keeps Save Project")
        self.run_frontend_node(r"""
i18n.setLang("zh");
assert.equal(i18n.t("project.create"), "创建项目");
assert.equal(i18n.t("project.save"), "保存项目");
i18n.setLang("en");
assert.equal(i18n.t("project.create"), "Create Project");

const attrs = new Map();
const submitBtn = {
  disabled: false,
  setAttribute(k, v) { attrs.set(k, String(v)); },
  removeAttribute(k) { attrs.delete(k); },
};
const field = (value = "") => ({ value, defaultValue: "" });
const elems = {
  "project-form": { querySelector: sel => sel === 'button[type="submit"]' ? submitBtn : null },
  "pf-color-hex": { value: "#F18a33", dataset: { editing: "true" } },
  "pf-name": field("Twice"), "pf-workspace": field("/tmp/twice"), "pf-desc": field(), "pf-instructions": field(),
  "pf-worktree-copy-paths": field(), "pf-worktree-setup-cmd": field(), "pf-worker-playbook": field(),
  "pf-check-cmd": field(), "pf-pinned": { checked: false },
  "pf-coord-driver": field(), "pf-worker-driver": field(),
  "toast-container": { appendChild() {} },
};
sandbox.document.getElementById = id => elems[id] || null;
sandbox.document.createElement = () => ({ classList: { add() {} }, addEventListener() {} });
sandbox.crypto = require("node:crypto").webcrypto;
state.catalog.drivers = [{ id: "claude", label: "Claude", available: true }];

(async () => {
const posts = [];
sandbox.fetch = (url, opts) => new Promise(resolve => posts.push({ url, opts, resolve }));
const failed = () => ({ ok: false, status: 502, statusText: "Bad Gateway", json: async () => ({ detail: "upstream timeout" }) });
const submit = () => submitProjectForm({ preventDefault() {} });
const settle = () => new Promise(resolve => setImmediate(resolve));

// Double click and Enter while the request runs send one POST.
const first = submit();
assert.equal(submitBtn.disabled, true, "create button is disabled while the request runs");
assert.equal(attrs.get("aria-busy"), "true");
await submit();
await submit();
assert.equal(posts.length, 1, "repeat submits while in flight are ignored");
assert.equal(JSON.parse(posts[0].opts.body).theme_color, "#f18a33");
assert.equal(posts[0].opts.method, "POST");
assert.match(posts[0].url, /\/api\/projects$/);
const key = posts[0].opts.headers.get("Idempotency-Key");
assert.match(key, /^[0-9a-f]{32}$/);
assert.equal(posts[0].opts.headers.get("Content-Type"), "application/json", "custom headers keep the JSON content type");

// An error re-enables the button; resubmitting the same form reuses the key.
posts[0].resolve(failed());
await first;
assert.equal(submitBtn.disabled, false, "create button re-enables after an error");
assert.equal(attrs.has("aria-busy"), false);
const retry = submit();
assert.equal(posts.length, 2);
assert.equal(posts[1].opts.headers.get("Idempotency-Key"), key, "a retry of the same form reuses its key");
assert.equal(posts[1].opts.body, posts[0].opts.body);
posts[1].resolve(failed());
await retry;

// A changed form is a new request with a new key.
elems["pf-name"].value = "Twice renamed";
const changed = submit();
assert.equal(posts.length, 3);
assert.notEqual(posts[2].opts.headers.get("Idempotency-Key"), key);
posts[2].resolve(failed());
await changed;
await settle();
assert.equal(submitBtn.disabled, false);
})().catch((err) => { console.error(err); process.exit(1); });
""")

    def test_driver_options_and_single_cli_defaults_via_node(self) -> None:
        self.run_frontend_node(r"""
const drivers = ["claude", "codex", "pi", "agy"];
const select = { options: [], appendChild(option) { this.options.push(option); } };
for (const installed of [...drivers, ""]) {
  state.catalog.drivers = drivers.map(id => ({ id, label: id, available: id === installed }));
  const [driver, model] = availableRuntime("claude", "default-model");
  assert.equal(driver, installed);
  assert.equal(model, installed === "claude" ? "default-model" : "");
}

// Unavailable agy stays hidden in selectors unless explicitly selected on a saved project/thread.
state.catalog.drivers = [
  { id: "claude", label: "Claude", available: true },
  { id: "codex", label: "Codex", available: false },
  { id: "pi", label: "Pi", available: false },
  { id: "agy", label: "Antigravity (agy)", available: false },
];
select.options.length = 0;
populateDriverSelect(select, "claude");
assert.deepEqual(select.options.map(o => o.value), ["claude", "codex", "pi"]);

// Installed agy appears at the end in catalog order (claude, codex, pi, agy).
state.catalog.drivers[3].available = true;
select.options.length = 0;
populateDriverSelect(select, "claude");
assert.deepEqual(select.options.map(o => o.value), ["claude", "codex", "pi", "agy"]);

state.catalog.drivers = [{ id: "agy", label: "agy", available: false }, { id: "codex", label: "codex" }];
for (const [lang, label] of [["en", "agy (not installed)"], ["zh", "agy（未安装）"]]) {
  i18n.setLang(lang);
  select.options.length = 0;
  populateDriverSelect(select, "agy");
  assert.equal(select.value, "agy", "keep a saved unavailable driver selected");
  assert.equal(select.options[0].disabled, true);
  assert.equal(select.options[0].textContent, label);
  assert.equal(select.options[1].disabled, false, "accept older catalogs without availability");
  assert.equal(select.options[1].textContent, "codex");
}

// Zero CLIs installed: new project modal shows setup notice and disables Create Project; editing remains enabled.
i18n.setLang("en");
const makeClassList = (initial = []) => {
  const set = new Set(initial);
  return {
    add(c) { set.add(c); },
    remove(c) { set.delete(c); },
    toggle(c, force) { force ? set.add(c) : set.delete(c); },
    contains(c) { return set.has(c); },
  };
};
const makeSelect = () => ({
  options: [], value: "", disabled: false, _innerHTML: "",
  get innerHTML() { return this._innerHTML; },
  set innerHTML(v) { this._innerHTML = v; if (v === "") { this.options.length = 0; this.value = ""; } },
  appendChild(opt) { this.options.push(opt); if (opt.selected) this.value = opt.value; },
  replaceChildren() { this.options.length = 0; this.value = ""; },
  closest() { return row; },
});
let insertedNotice = null;
const row = {
  classList: makeClassList(),
  before(node) { insertedNotice = node; },
};
const saveBtn = { disabled: false };
const form = {
  querySelector(sel) {
    if (sel === '[data-i18n="project.cliSetup"]') {
      return insertedNotice ? { remove() { insertedNotice = null; } } : null;
    }
    if (sel === 'button[type="submit"]') return saveBtn;
    return null;
  },
};
const elems = {
  "project-form": form,
  "pf-coord-driver": makeSelect(),
  "pf-worker-driver": makeSelect(),
  "pf-coord-model": makeSelect(),
  "pf-worker-model": makeSelect(),
  "pf-coord-effort": makeSelect(),
  "pf-worker-effort": makeSelect(),
};
sandbox.document.getElementById = id => elems[id] || null;
sandbox.document.createElement = () => ({
  dataset: {}, className: "", textContent: "",
  setAttribute(k, v) { this[k] = v; },
});
state.catalog.defaults = { coordinator_driver: "claude", coordinator_model: "", worker_driver: "claude", worker_model: "" };
state.catalog.drivers = [
  {
    id: "claude", label: "Claude", available: false,
    models: [
      { id: "", label: "CLI default", efforts: ["low", "medium", "high", "xhigh", "max"] },
      { id: "opus", label: "Claude Opus 4.6", efforts: ["low", "medium", "high", "max"] },
      { id: "sonnet", label: "Claude Sonnet 4.6", efforts: ["low", "medium", "high", "max"] },
    ],
    efforts: ["low", "medium", "high", "xhigh", "max"],
  },
  { id: "codex", label: "Codex", available: false, models: [] },
  { id: "pi", label: "Pi", available: false, models: [] },
  { id: "agy", label: "Antigravity (agy)", available: false, models: [] },
];
renderProjectRuntimeFields(null);
assert.equal(saveBtn.disabled, true, "Create Project must be disabled when zero CLIs are installed");
assert.ok(insertedNotice && insertedNotice.dataset.i18n === "project.cliSetup", "setup notice must be inserted");
assert.ok(!insertedNotice.textContent.includes("agy"), "setup notice should not mention agy");
renderProjectRuntimeFields({ id: "proj_1", coordinator_driver: "claude", coordinator_model: "sonnet", worker_driver: "claude", worker_model: "sonnet" });
assert.equal(saveBtn.disabled, false, "editing an existing project stays enabled");
assert.equal(elems["pf-coord-model"].value, "sonnet", "editing existing project preserves explicit stored model");
state.catalog.drivers[0].available = true;
renderProjectRuntimeFields(null);
assert.equal(saveBtn.disabled, false, "Create Project re-enables once a CLI is installed");
assert.equal(insertedNotice, null, "setup notice clears once a CLI is installed");
assert.equal(elems["pf-coord-driver"].value, "claude");
assert.equal(elems["pf-coord-model"].value, "", "new project with claude defaults to CLI default (empty model)");
assert.equal(elems["pf-coord-model"].options.find(o => o.selected)?.textContent, "CLI default");
assert.equal(elems["pf-coord-effort"].disabled, false, "effort select stays enabled for claude CLI default");
assert.deepEqual(elems["pf-coord-effort"].options.map(o => o.value), ["", "low", "medium", "high", "xhigh", "max"]);

// Runtime picker omits unavailable agy tab and never emits an agy install hint.
const makeNode = (id = "") => ({
  id, value: "", innerHTML: "", textContent: "", disabled: false, scrollTop: 0,
  children: [], dataset: {}, style: { setProperty() {} },
  classList: makeClassList(),
  setAttribute() {}, removeAttribute() {}, getAttribute() { return "false"; },
  querySelector() { return null; }, querySelectorAll() { return []; },
  replaceChildren() {}, contains() { return false; },
  getBoundingClientRect() { return { left: 0, right: 300, top: 200, bottom: 240 }; },
});
const pickerNodes = {
  "btn-runtime-picker": makeNode("btn-runtime-picker"),
  "runtime-picker-menu": makeNode("runtime-picker-menu"),
  "runtime-picker-hint": makeNode("runtime-picker-hint"),
  "runtime-picker-tabs": makeNode("runtime-picker-tabs"),
  "runtime-picker-panel": makeNode("runtime-picker-panel"),
  "runtime-picker-filter": makeNode("runtime-picker-filter"),
  "runtime-picker-custom": makeNode("runtime-picker-custom"),
  "runtime-picker-custom-model": makeNode("runtime-picker-custom-model"),
  "runtime-picker-models": makeNode("runtime-picker-models"),
  "runtime-picker-empty": makeNode("runtime-picker-empty"),
  "runtime-picker-effort": makeNode("runtime-picker-effort"),
  "runtime-picker-effort-group": makeNode("runtime-picker-effort-group"),
  "composer-wrap": makeNode("composer-wrap"),
  "slash-menu": makeNode("slash-menu"),
  "worker-git-menu": makeNode("worker-git-menu"),
  "btn-worker-git": makeNode("btn-worker-git"),
};
sandbox.CSS = { escape: s => String(s) };
sandbox.window.innerWidth = 1024;
sandbox.window.innerHeight = 768;
state.catalog.drivers = [
  { id: "claude", label: "Claude", available: true, models: [{ id: "", label: "CLI default" }] },
  { id: "codex", label: "Codex", available: false, models: [{ id: "", label: "CLI default" }] },
  { id: "pi", label: "Pi", available: true, models: [{ id: "", label: "CLI default" }] },
  { id: "agy", label: "Antigravity (agy)", available: false, models: [{ id: "", label: "CLI default" }] },
];
state.threads = [{ id: "thr_1", driver: "claude", model: "", effort: "" }];
const pane = { activeThreadId: "thr_1", el: id => pickerNodes[id] || makeNode(id), runtimePicker: null, slashMenu: null, workerGitMenu: null };
openRuntimePicker(pane);
assert.ok(!pickerNodes["runtime-picker-tabs"].innerHTML.includes('data-driver="agy"'), "unavailable agy tab must be omitted");
assert.ok(pickerNodes["runtime-picker-tabs"].innerHTML.includes('data-driver="claude"'));
assert.ok(!pickerNodes["runtime-picker-hint"].textContent.includes("Agy"), "install hint must not mention Agy");
assert.ok(pickerNodes["runtime-picker-hint"].textContent.includes("Codex"), "install hint still covers unavailable public drivers");

// A historical thread may have a driver that the server no longer offers.
state.catalog.drivers.shift();
state.threads[0].model = "old-model";
openRuntimePicker(pane);
assert.equal(pane.runtimePicker.driverId, "pi");
assert.doesNotMatch(pickerNodes["runtime-picker-tabs"].innerHTML, /claude/i);
assert.doesNotMatch(pickerNodes["runtime-picker-hint"].textContent, /claude/i);
assert.equal(formatRuntimeTriggerLabel("claude", "old-model", "", state.threads[0]).label, i18n.t("usage.unavailable"));
renderProjectRuntimeFields({coordinator_driver:"claude", coordinator_model:"old-model", worker_driver:"pi"});
assert.equal(elems["pf-coord-driver"].value, "");
assert.equal(elems["pf-coord-model"].options.length, 0);
assert.ok(!elems["pf-coord-driver"].options.some(o => /claude/i.test(o.textContent)));
const quotas = sandbox.window.helpers.renderUsageQuotas([{driver:"codex", meters:[], status:"ok"}]);
assert.match(quotas, /data-driver="codex"/);
assert.doesNotMatch(quotas, /claude/i);

state.threads = [{ id: "thr_2", driver: "agy", model: "", effort: "" }];
pane.activeThreadId = "thr_2";
openRuntimePicker(pane);
assert.ok(pickerNodes["runtime-picker-tabs"].innerHTML.includes('data-driver="agy"'), "active agy thread keeps agy tab visible");
assert.ok(!pickerNodes["runtime-picker-hint"].textContent.includes("Agy"), "active unavailable agy thread must not emit Agy install nag");
state.catalog.drivers = [];
renderProjectRuntimeFields(null);
assert.equal(saveBtn.disabled, true);
assert.doesNotMatch(insertedNotice.textContent, /claude/i);
""")

    def test_docx_preview_helpers_via_node(self) -> None:
        """Word previews reject unsafe links, remote CSS and archives that expand too far."""
        self.run_frontend_node(r"""
const { isDocxName, docxZipEntries, safeDocxHref, safeDocxImage, sanitizeDocxCss } = sandbox.window.helpers;
// Builds a ZIP with real local headers; `declared` lets an entry lie about its size.
function zip(entries) {
  const parts = [], central = [];
  let offset = 0;
  for (const { name, data = "", method = 0, flags = 0 } of entries) {
    const n = Buffer.from(name), body = Buffer.from(data);
    const local = Buffer.alloc(30);
    local.writeUInt32LE(0x04034b50, 0);
    local.writeUInt16LE(method, 8);
    local.writeUInt32LE(body.length, 18);
    local.writeUInt16LE(n.length, 26);
    parts.push(local, n, body);
    const entry = Buffer.alloc(46);
    entry.writeUInt32LE(0x02014b50, 0);
    entry.writeUInt16LE(flags, 8);
    entry.writeUInt16LE(method, 10);
    entry.writeUInt32LE(body.length, 20);
    entry.writeUInt32LE(1, 24);
    entry.writeUInt16LE(n.length, 28);
    entry.writeUInt32LE(offset, 42);
    central.push(entry, n);
    offset += 30 + n.length + body.length;
  }
  const directory = Buffer.concat(central);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0);
  end.writeUInt16LE(entries.length, 8);
  end.writeUInt16LE(entries.length, 10);
  end.writeUInt32LE(directory.length, 12);
  end.writeUInt32LE(offset, 16);
  const buf = Buffer.concat([...parts, directory, end]);
  return buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.length);
}
const entries = docxZipEntries(zip([
  { name: "word/document.xml", data: "<w:document/>", method: 8 },
  { name: "word/", data: "" },
  { name: "word/media/a.png", data: "PNGDATA" },
]));
assert.deepEqual(JSON.parse(JSON.stringify(entries.map(e => [e.name, e.method, Buffer.from(e.data).toString()]))), [
  ["word/document.xml", 8, "<w:document/>"], ["word/", 0, ""], ["word/media/a.png", 0, "PNGDATA"],
]);
assert.throws(() => docxZipEntries(new ArrayBuffer(64)), /not a ZIP archive/);
assert.equal(docxZipEntries(zip(Array.from({ length: 2000 }, (_, i) => ({ name: "f" + i })))).length, 2000);
assert.throws(() => docxZipEntries(zip(Array.from({ length: 2001 }, (_, i) => ({ name: "f" + i })))), /too many ZIP entries/);
assert.throws(() => docxZipEntries(zip([{ name: "a", flags: 1 }])), /encrypted/);
const brokenDirectory = new Uint8Array(zip([{ name: "a", data: "x" }]));
brokenDirectory[32] = 0;  // central directory signature
assert.throws(() => docxZipEntries(brokenDirectory.buffer), /corrupt ZIP directory/);
const brokenLocal = new Uint8Array(zip([{ name: "a", data: "x" }]));
brokenLocal[0] = 0;  // local header signature
assert.throws(() => docxZipEntries(brokenLocal.buffer), /corrupt ZIP entry/);
const overlong = new Uint8Array(zip([{ name: "a", data: "x" }]));
new DataView(overlong.buffer).setUint32(32 + 20, 1 << 20, true);  // compressed size past the end
assert.throws(() => docxZipEntries(overlong.buffer), /corrupt ZIP entry/);

assert.equal(isDocxName("Report.DOCX"), true);
assert.equal(isDocxName("report.doc"), false);
assert.equal(isDocxName("docx"), false);

assert.equal(safeDocxHref("https://example.com/a b"), "https://example.com/a%20b");
assert.equal(safeDocxHref("mailto:team@example.com"), "mailto:team@example.com");
for (const bad of ["javascript:alert(1)", " JaVaScRiPt:alert(1)", "java\tscript:alert(1)", "\u0001javascript:alert(1)",
                   "data:text/html,<script>alert(1)</script>", "vbscript:msgbox", "file:///etc/passwd",
                   "/api/projects", "relative.html", "#", "#section", "about:blank#_Toc1", "about:blank", "blob:http://x/1", ""]) {
  assert.equal(safeDocxHref(bad), null, bad);
}
assert.equal(safeDocxImage("data:image/png;base64,AAAA"), "data:image/png;base64,AAAA");
assert.equal(safeDocxImage("https://tracker.example/pixel.png"), null);
assert.equal(safeDocxImage("data:text/html;base64,AAAA"), null);
assert.equal(safeDocxImage("blob:http://127.0.0.1/1"), null);
assert.equal(safeDocxImage("data:image/svg+xml;base64,PHN2Zz4="), null);
assert.equal(safeDocxImage("data:image/jpeg;base64,AAAA"), "data:image/jpeg;base64,AAAA");

const css = sanitizeDocxCss(`@import url("https://fonts.example/x.css"); p { background: url(https://tracker.example/a.png); }
  .a { background-image: url( 'data:image/png;base64,AAAA' ); } .b { content: "</style><meta http-equiv=refresh>"; }
  .c { background: image-set("https://x.example/1.png" 1x); width: expression(alert(1)); }`);
assert.ok(!/https?:/.test(css), css);
assert.ok(!css.includes("<"), css);
assert.ok(!/@import/i.test(css), css);
assert.ok(!/expression\(/i.test(css), css);
assert.ok(css.includes("url( 'data:image/png;base64,AAAA' )"), css);
""")

    def test_code_highlight_languages_and_balanced_lines(self) -> None:
        self.run_frontend_node(r"""
const { languageFor, splitLines, highlight } = win.TerraceCode;
for (const [file, expected] of Object.entries({
  "pkg/foo.PYI": "python", ".tsx": "typescript", "go": "go", "main.mjs": "javascript",
  "zsh": "bash", "shell": "shell", "yml": "yaml", "toml": "ini", "rs": "rust", "h": "c",
  "hpp": "cpp", "C++": "cpp", "C#": "csharp", "htm": "xml", "svg": "xml", "md": "markdown",
  "src/Makefile": "makefile", "Dockerfile": "dockerfile", "patch": "diff", "ps1": "powershell",
  "__proto__": "plaintext", "unknown": "plaintext",
})) assert.equal(languageFor(file), expected, file);
assert.equal(languageFor("run", "text/x-python; charset=UTF-8"), "python");
assert.equal(languageFor("run", "application/ld+json"), "json");
assert.equal(languageFor("file.js", "text/html"), "javascript");
for (const [lang, source, token] of [
  ["python", '\"\"\"start\n\nend\"\"\"\npass', "string"],
  ...["c", "javascript", "go"].map(lang => [lang, "/* start\n\nend */\nreturn", "comment"]),
]) {
  const lines = splitLines(highlight(source, lang));
  assert.equal(lines.length, 4);
  for (let i = 0; i < 3; i++) {
    assert.equal(lines[i], '<span class="hljs-' + token + '">' +
      win.TerraceDOM.escHtml(source.split("\n")[i]) + '</span>');
  }
  assert.doesNotMatch(lines[3], new RegExp("hljs-" + token));
}
const a = '<span class="hljs-string">', b = '<span class="hljs-subst">';
const end = "</span>";
assert.deepEqual(Array.from(splitLines(a + "a" + b + "b\nc" + end + "\nd" + end + "\n")),
  [a + "a" + b + "b" + end + end, a + b + "c" + end + end, a + "d" + end, ""]);
""")

    def test_code_preview_anchors_and_plaintext_fallback(self) -> None:
        self.run_frontend_node(r"""
const { lineRange, renderFile } = win.TerraceCode;
const lines = Array.from({length: 150}, (_, i) => "line " + (i + 1));
const text = lines.join("\n");
for (const [anchor, expected] of [
  ["#L116", [116,116]], ["l116", [116,116]], ["#L116-l128", [116,128]],
  ["#L116-128", [116,128]], ["#116", [116,116]], ["#116-128", [116,128]],
  ["116-l128", [116,128]], ["#L128-L116", [116,128]], ["l5-l2", [2,5]],
  ["#L0-L900", [1,150]], ["L151", [150,150]], ["L0", [1,1]], ["0002-9999", [2,150]],
]) {
  assert.deepEqual(Object.values(lineRange(anchor, 150)), expected);
  const {start, end} = fileLineSelection(text, anchor);
  assert.equal(text.slice(start, end), lines.slice(expected[0] - 1, expected[1]).join("\n"));
}
for (const bad of ["#L1-x", "#", "", "#L-1", "L1-L2 onclick=x"]) {
  assert.equal(lineRange(bad, 10), null);
  assert.equal(fileLineSelection("a\nb", bad), null);
}
const info = {name: "example.py", line_anchor: "#L3-L2"};
const source = 'def greet():\r\n    \"\"\"hello\rworld\"\"\"\n    return "<img src=x onerror=alert(1)>"';
const html = renderFile(source, info);
assert.ok(html.includes("hljs-keyword"));
assert.equal((html.match(/is-target/g) || []).length, 2);
assert.doesNotMatch(html, /<img/);
assert.match(html, /&lt;img/);
assert.doesNotMatch(renderFile(source, {name:"file.unknown"}), /hljs-|<img/);
for (const large of [source + "界".repeat(90000), source + "\n".repeat(6000)]) {
  const result = renderFile(large, info);
  assert.doesNotMatch(result, /hljs-|<img/);
  assert.match(result, /is-target" data-line="2/);
  assert.match(result, /&lt;img/);
}
""")

    def test_fenced_code_highlight_and_mermaid_isolation(self) -> None:
        self.run_frontend_node(r"""
const fence = (lang, body) => "```" + lang + "\n" + body + "\n```";
const code = 'def greet(): return "</code><script>alert(1)</script>"';
const text = fence("py", code);
const html = renderMessageMarkdown(text);
assert.match(html, /copy-code-btn.*lang-py.*hljs-keyword/);
assert.doesNotMatch(html, /<script>/);
assert.match(html, /&lt;script&gt;/);
assert.equal(renderMessageMarkdown(text), html);
assert.ok([...markdownHtmlCache.values()].includes(html));
for (const block of [fence("", code), fence("unknown", code), fence("py", code + "界".repeat(22000))]) {
  assert.doesNotMatch(renderMarkdown(block), /hljs-|<script>/);
}
const diagram = renderMarkdown(fence("Mermaid", "graph LR\nA --> B"));
assert.match(diagram, /<terrace-mermaid .*data-mermaid-closed/);
assert.doesNotMatch(diagram, /hljs-|copy-code-btn/);
for (const lang of ["c++", "c#"]) {
  const legacy = renderMarkdown("- " + fence(lang, "int value = 42;"));
  assert.ok(legacy.includes('class="lang-' + lang + '"'));
  assert.match(legacy, /hljs-number/);
}
delete win.TerraceCode;
const fallback = renderMarkdown(text);
assert.match(fallback, /copy-code-btn.*lang-py.*&lt;script&gt;/);
assert.doesNotMatch(fallback, /hljs-|<script>/);
""")

    def test_file_editor_helpers_via_node(self) -> None:
        self.run_frontend_node(r"""
const plain = value => JSON.parse(JSON.stringify(value));
const lines = Array.from({length: 22}, (_, i) => "Line " + (i + 1));
const text = lines.join("\n");
const selection = fileLineSelection(text, "#L10-L20");
assert.equal(selection.start, text.indexOf("Line 10"));
assert.equal(text.slice(selection.start, selection.end), lines.slice(9, 20).join("\n"));
assert.deepEqual(plain(fileLineSelection("a\nb", "#L100")), {start: 2, end: 3});
assert.deepEqual(plain(fileLineSelection("a\n", "L2")), {start: 2, end: 2});
assert.deepEqual(plain(fileLineSelection(text, "L0")), {start: 0, end: 6});
assert.equal(fileLineSelection(text, "section-heading"), null);

const applyIndent = (text, start, end, outdent) => {
  const edit = indentFileText(text, start, end, outdent);
  return [text.slice(0, edit.start) + edit.replacement + text.slice(edit.end), edit.selectionStart, edit.selectionEnd];
};
assert.deepEqual(applyIndent("hi", 1, 1, false), ["h  i", 3, 3]);
assert.deepEqual(applyIndent("a\nb\nc", 0, 4, false), ["  a\n  b\nc", 2, 8]);
assert.deepEqual(applyIndent("  a\n  b\nc", 2, 8, true), ["a\nb\nc", 0, 4]);
assert.deepEqual(applyIndent(" \n\tb", 1, 3, true), ["\nb", 0, 1]);
assert.deepEqual(applyIndent("\n  a", 0, 0, true), ["\n  a", 0, 0]);
assert.deepEqual(applyIndent("  a", 1, 1, true), ["a", 0, 0]);

for (const preview_kind of ["markdown", "text"]) {
  assert.equal(normalizeFileInfo({preview_kind}).editable, true);
  assert.equal(normalizeFileInfo({preview_kind, truncated: true}).editable, false);
  assert.equal(normalizeFileInfo({preview_kind, editable: false}).editable, false);
}
assert.equal(normalizeFileInfo({preview_kind: "binary"}).editable, false);
assert.equal(normalizeFileInfo({preview_kind: "pdf", editable: true}).editable, true);
assert.equal(normalizeFileInfo({}).outside_workspace, false);
assert.equal(normalizeFileInfo({outside_workspace: true}).outside_workspace, true);
const response = parseFileJson(String.raw`{"conflict":true,"current":{"mtime_ns":1760000000000000013,"content_text":"quoted \"mtime_ns\":12, text"}}`);
assert.equal(response.current.mtime_ns, "1760000000000000013");
assert.equal(response.current.content_text, 'quoted "mtime_ns":12, text');
assert.equal(fileConflict({status: 409, data: response}), response.current);
assert.equal(fileConflict({status: 409, data: {conflict: false}}), null);
assert.equal(fileConflict({status: 500, data: response}), null);
const payload = fileWritePayload({
  path: "/tmp/a.txt", draft: "a\nb", contentText: "a\r\n", threadId: "thr_test",
  info: {mtime_ns: "1760000000000000013", sha256: "previous"}, create: false,
}, true);
assert.match(payload, /"expected_mtime_ns":1760000000000000013}/);
assert.deepEqual(JSON.parse(payload), {
  path: "/tmp/a.txt", content: "a\r\nb", thread_id: "thr_test",
  expected_sha256: "previous", force: true, create: false,
  expected_mtime_ns: Number("1760000000000000013"),
});
const mixed = fileWritePayload({
  path: "mixed.txt", draft: "a\nB\nc\nd", contentText: "a\r\nb\nc\rd",
  info: {}, create: false,
}, false);
assert.equal(JSON.parse(mixed).content, "a\r\nB\nc\rd");
assert.deepEqual(plain(splitPickerPath("notes.md")), {dir: ".", filter: "notes.md"});
assert.deepEqual(plain(splitPickerPath("~/docs/rea")), {dir: "~/docs", filter: "rea"});
assert.deepEqual(plain(splitPickerPath("/")), {dir: "/", filter: ""});
""")

    def test_board_cancels_superseded_loads(self) -> None:
        self.run_frontend_node(r"""
const { loadBoard, saveBoard } = win.helpers;
sandbox.AbortController = AbortController;
const calls = [];
sandbox.fetch = (url, { signal }) => new Promise((resolve, reject) => {
  calls.push({ signal, reject, reply: (version, content) => resolve({ ok: true,
    json: () => ({ board: { version, content, title: "Release", max_bytes: 65536 } }) }) });
});
(async () => {
  const doc = { id: "project" }, other = { id: "other" };
  const first = loadBoard(doc);
  const unrelated = loadBoard(other);
  const second = loadBoard(doc);
  assert.equal(calls[0].signal.aborted, true);
  assert.equal(calls[1].signal.aborted, false);
  // A response already being parsed can still arrive after abort.
  calls[0].reply(1, "old");
  await first;
  assert.equal(doc.base, undefined);
  const third = loadBoard(doc);
  assert.equal(calls[2].signal.aborted, true);
  calls[2].reject(calls[2].signal.reason);
  calls[1].reject(new DOMException("Cancelled", "AbortError"));
  await Promise.all([second, unrelated]);
  assert.equal(doc.error, "");
  assert.equal(other.error, "");
  calls[3].reply(2, "latest");
  await third;
  assert.equal(doc.text, "latest");

  const refresh = loadBoard(doc);
  doc.editing = true;
  doc.text = "draft";
  const saving = saveBoard(doc);
  assert.equal(calls[4].signal.aborted, true);
  calls[5].reply(3, "draft");
  await saving;
  calls[4].reject(new Error("late response"));
  await refresh;
  assert.equal(doc.base.version, 3);
  assert.equal(doc.error, "");
  const offline = loadBoard(doc);
  calls[6].reject(new Error("offline"));
  await offline;
  assert.equal(doc.error, i18n.t("board.loadError"));
})().catch(e => { console.error(e); process.exitCode = 1; });
""")

    def test_board_delegates_markdown_actions_and_syncs_thread_links(self) -> None:
        self.run_frontend_node(r"""
const { wireBoard, syncThreadRefLinks, stubFilePreview } = win.helpers;
state.activeProjectId = "project";
function surface() {
  const handlers = {};
  const body = { mediaContext: { projectId: "project", threadId: "thread" },
    addEventListener(type, handler) { handlers[type] = handler; } };
  return { handlers, append() {}, addEventListener() {},
    querySelector: selector => selector === ".board-preview" ? body : null };
}
const dock = surface(), page = surface();
const roots = { "board-dock": dock, "board-page": page, "board-template": { content: { cloneNode() {} } } };
sandbox.document.getElementById = id => roots[id];
win.addEventListener = () => {};
wireBoard();
const files = [], copies = [];
stubFilePreview((path, label, context) => files.push([path, label, context.projectId, context.threadId, context.literal]));
sandbox.navigator = { clipboard: { writeText: text => copies.push(text) } };
sandbox.setTimeout = () => {};
function click(view, selector, dataset = {}) {
  const btn = { dataset, textContent: "Open", getAttribute: () => null,
    matches: s => s === selector, closest: () => null,
    parentElement: { querySelector: () => ({ textContent: "echo ready\n" }) } };
  // The clicked element can be a nested image or a formatted link caption.
  view.handlers.click({ type: "click", target: { closest: s => s.includes(selector) ? btn : null } });
}
click(dock, ".copy-code-btn");
click(page, ".local-file-ref", { previewPath: "./notes.md" });
click(dock, ".md-media-img-btn", { filePath: "chart.png" });
click(page, ".md-media-action", { filePath: "demo.mp4" });
assert.deepEqual(copies, ["echo ready\n"]);
assert.deepEqual(files, [
  ["./notes.md", "Open", "project", "thread", false],
  ["chart.png", "Open", "project", "thread", true],
  ["demo.mp4", "Open", "project", "thread", true],
]);
const dot = { setAttribute() {} };
const link = { dataset: { jumpThread: "worker" }, classList: { contains: () => false, toggle() {} },
  querySelector: s => s === ".status-dot" ? dot : null };
sandbox.document.querySelectorAll = s => s.includes(".board-preview") ? [link] : [];
state.threads = [{ id: "worker", title: "Review", role: "worker", status: "running" }];
syncThreadRefLinks();
assert.equal(dot.className, "status-dot running");
state.threads[0].status = "done";
syncThreadRefLinks();
assert.equal(dot.className, "status-dot done");
""")

    def test_markdown_inline_media_stays_local_and_escapes_paths_via_node(self) -> None:
        self.run_frontend_node(r"""
const context = { projectId: "proj_test", threadId: "thr_test" };
const render = (text) => renderMarkdown(text, undefined, context);
const plot = render("![Plot](file:///path/plot.png)");
assert.match(plot, /<button type="button" class="md-media-img-btn" data-file-path="file:\/\/\/path\/plot\.png"/);
assert.match(plot, /<img src="\/api\/projects\/proj_test\/files\/raw\?path=file%3A%2F%2F%2Fpath%2Fplot\.png&amp;thread_id=thr_test&amp;literal=1" alt="Plot" loading="lazy">/);
const demo = render("![Demo](file:///path/demo.mp4)");
assert.match(demo, /<video class="md-media-video" controls playsinline preload="metadata" src="\/api\/projects\/proj_test\/files\/raw\?/);
assert.match(demo, /&amp;download=1" download="demo\.mp4"/);
assert.match(demo, />Preview<\/button>/);
for (const ext of ["png", "jpg", "jpeg", "gif", "webp", "avif"]) {
  assert.match(render(`![](images/plot.${ext})`), /<img .* alt=""/);
}
for (const ext of ["mp4", "webm", "mov", "m4v"]) {
  assert.match(render(`![Demo](~/movies/clip.${ext})`), /<video /);
}
for (const ext of ["svg", "html", "pdf", "txt"]) {
  const chip = render(`![File](images/media.${ext})`);
  assert.match(chip, /<span role="button" tabindex="0" class="local-file-ref file-ref-link" data-file-path="images\/media\./);
  assert.doesNotMatch(chip, /<(?:img|video|button)\b/);
}
assert.equal(render("![Pixel](https://tracker.example/pixel.png)"),
  '<p><a href="https://tracker.example/pixel.png" target="_blank" rel="noopener noreferrer">Pixel</a></p>');
for (const url of ["javascript:alert(1)", "data:image/png;base64,AAAA", "//tracker.example/pixel.png", "file://tracker.example/pixel.png"]) {
  assert.doesNotMatch(render(`![Unsafe](${url})`), /<(?:img|video|a|button|span)\b/);
}
assert.doesNotMatch(renderMarkdown("![Plot](file:///path/plot.png)"), /<(?:img|video)\b/);
assert.doesNotMatch(render("`![Plot](file:///path/plot.png)`"), /<img\b/);
assert.doesNotMatch(render("\\![Plot](file:///path/plot.png)"), /<img\b/);
const escaped = render('!["<strong> &](</tmp/odd "path"#50%(1).png>)');
assert.match(escaped, /data-file-path="\/tmp\/odd &quot;path&quot;#50%\(1\)\.png"/);
assert.match(escaped, /path=%2Ftmp%2Fodd%20%22path%22%2350%25\(1\)\.png&amp;/);
assert.match(escaped, /alt="&quot;&lt;strong&gt; &amp;"/);
assert.doesNotMatch(escaped, /<strong>/);
assert.match(render("![File](images/plot(1).png)"), /path=images%2Fplot\(1\)\.png/);
assert.match(render('![Plot](plot.png "Figure 1")'), /path=plot\.png&amp;/);
assert.match(render('![Plot](file:///path/plot%2Epng)'), /<img /);
assert.doesNotMatch(render("```md\n![Plot](plot.png)"), /<img\b/);
assert.match(renderMarkdown("![Sibling](./chart.png)", undefined, {
  ...context, directory: "/repo/docs/",
}), /data-file-path="\/repo\/docs\/\.\/chart\.png"/);
setMediaProject(context.projectId);
const report = id => `[Worker Update] [Worker](thread://${id})\n- Report:\n![Chart](chart.png)`;
const batch = renderWorkerReportMarkdown([report("thr_first"), "[Handoff req_abc123]\n" + report("thr_second")].join("\n\n---\n\n"));
assert.match(batch, /<\/div><hr \/><div data-media-thread-id="thr_second">/);
assert.match(batch, /data-media-thread-id="thr_first"[^]*?path=chart\.png&amp;thread_id=thr_first/);
assert.match(batch, /data-media-thread-id="thr_second"[^]*?path=chart\.png&amp;thread_id=thr_second/);
i18n.setLang("zh");
assert.match(render("![Demo](clip.webm)"), />预览<\/button>/);
""")

    def test_library_evidence_previews_and_downloads_via_node(self) -> None:
        self.run_frontend_node(r"""
const element = tag => ({
  tag, style: {}, children: [], classList: { add() {}, remove() {} },
  querySelector() { return null; },
  addEventListener(event, fn) { this[event] = fn; },
  appendChild(child) { this.children.push(child); },
  replaceChildren(...children) { this.children = children; },
});
const nodes = Object.fromEntries([
  "library-list", "modal-library", "lib-modal-title", "lib-modal-meta", "lib-modal-media",
  "lib-modal-content", "lib-modal-download",
].map(id => [id, element("div")]));
sandbox.document.createElement = element;
sandbox.document.getElementById = id => nodes[id] || null;
state.activeProjectId = "p";
state.library = [
  { id: "shot", filename: "shot.png", mime_type: "image/png" },
  { id: "doc", filename: "report.pdf", mime_type: "application/pdf", content_text: "Summary" },
  { id: "log", filename: "run.log", mime_type: "text/plain", content_text: "Test output" },
].map(item => ({ ...item, kind: "evidence", title: item.filename }));
const base = "/api/projects/p/library/";
sandbox.fetch = async url => ({ ok: true, json: async () => ({
  item: state.library.find(item => url === base + item.id),
}) });
(async () => {
  i18n.setLang("en");
  win.helpers.renderLibrary();
  const cards = nodes["library-list"].children;
  assert.equal(cards.length, state.library.length);
  for (const [index, item] of state.library.entries()) {
    const html = cards[index].innerHTML;
    assert.ok(html.includes(">Evidence</span>"));
    assert.ok(html.includes('href="' + base + item.id + '/download" download="' + item.filename + '"'));
    assert.equal(html.includes('class="library-card-thumb"'), item.id === "shot");
  }
  const [shot, pdf, log] = cards;
  assert.ok(shot.innerHTML.includes('src="' + base + 'shot/download?inline=1"'));
  i18n.setLang("zh");
  await shot.click();
  const media = nodes["lib-modal-media"];
  assert.match(nodes["lib-modal-meta"].textContent, /^证据 · shot\.png/);
  assert.equal(media.children[0].src, base + "shot/download?inline=1");
  win.navigator = { pdfViewerEnabled: true };
  await pdf.click();
  assert.equal(media.children[0].type, "application/pdf");
  assert.equal(media.children[0].data, base + "doc/download?inline=1");
  win.navigator.pdfViewerEnabled = false;
  await pdf.click();
  assert.equal(media.children.length, 0);
  assert.equal(nodes["lib-modal-content"].textContent, "Summary");
  await log.click();
  assert.equal(media.children.length, 0);
  assert.equal(nodes["lib-modal-content"].textContent, "Test output");
  assert.equal(nodes["lib-modal-download"].href, base + "log/download");
})().catch(err => { console.error(err); process.exitCode = 1; });
""")

    def test_video_attachment_helper_and_styles(self) -> None:
        self.run_frontend_node(r"""
for (const mime of ["video/mp4", "video/quicktime", "video/webm", "video/ogg", "video/mp4; codecs=avc1"]) {
  assert.equal(isVideoAttachment({ filename: "recording", mime_type: mime, is_image: false }), true, mime);
}
for (const ext of ["mp4", "mov", "webm", "m4v", "MOV"]) {
  assert.equal(isVideoAttachment({ filename: `clip.${ext}`, mime_type: "application/octet-stream", is_image: false }), true, ext);
  assert.equal(isVideoAttachment({ filename: `clip.${ext}`, is_image: false }), true, ext);
}
for (const bad of [
  null,
  { filename: "photo.png", mime_type: "image/png", is_image: true },
  { filename: "photo.mp4", mime_type: "image/png", is_image: true },
  { filename: "evil.mp4", mime_type: "text/html", is_image: false },
  { filename: "notes.txt", mime_type: "text/plain", is_image: false },
  { filename: "doc.pdf", mime_type: "application/pdf", is_image: false },
]) {
  assert.equal(isVideoAttachment(bad), false, JSON.stringify(bad));
}
""")
        css = frontend_source("css")
        card = css.split(".msg-att-video {", 1)[1].split("}", 1)[0]
        self.assertIn("max-width: min(360px, 100%);", card)
        player = css.split(".msg-att-video-player {", 1)[1].split("}", 1)[0]
        self.assertIn("max-height: 260px;", player)
        self.assertIn(".msg-att-video-caption {", css)
        self.assertIn(".att-chip-video > .ico {", css)

    def test_recording_micro_ux_css_and_i18n(self) -> None:
        css = frontend_source("css")
        js = frontend_source("js")
        self.assertIn(".msg-meta.is-quiet {", css)
        user_wrap = css.split(".msg-wrap.role-user {", 1)[1].split("}", 1)[0]
        self.assertIn("align-items: flex-end;", user_wrap)
        user_bubble = css.split(".msg-wrap.role-user .msg-bubble {", 1)[1].split("}", 1)[0]
        self.assertIn("width: fit-content;", user_bubble)
        self.assertIn("max-width: min(82%, var(--user-bubble-max-width));", user_bubble)
        self.assertIn("@media (hover: hover)", css)
        hover_media = css.split("@media (hover: hover) {", 1)[1].split("@media (hover: none)", 1)[0]
        self.assertNotIn("position: absolute", hover_media)
        self.assertNotIn("top: -", hover_media)
        footer_rule = css.split(".msg-hover-footer {", 1)[1].split("}", 1)[0]
        self.assertIn("justify-content: space-between;", footer_rule)
        self.assertIn(".msg-wrap:focus-within > .msg-hover-footer", css)
        self.assertIn(".msg-hover-actions", css)
        self.assertIn(".coord-dispatch-rows {", css)
        self.assertIn(".coord-dispatch-row.is-running .status-dot {", css)
        self.assertNotIn("dispatchOrb", css)
        self.assertIn(".dispatch-plan-popover {", css)
        self.assertIn(".dispatch-plan-popover::after {", css)
        self.assertIn("mark-unread-btn msg-read-action", js)

    def test_manual_resolve_only_dismisses_the_original_view_via_node(self) -> None:
        self.run_frontend_node(r"""
const main = {id: "primary", project_id: "project", role: "coordinator", is_default: true};
const peer = {...main, id: "peer", is_default: false};
const worker = {id: "worker", project_id: "project", role: "worker", parent_thread_id: peer.id, status: "done"};
const other = {...worker, id: "other"};
state.activeProjectId = main.project_id;
state.threads = [main, peer, worker, other];
conversationPanes.coordinator = {activeThreadId: peer.id};
conversationPanes.worker = {activeThreadId: worker.id};
const actions = {}, destinations = [];
sandbox.document.getElementById = id => ({
  addEventListener: (_, fn) => actions[id] = fn, classList: {add() {}}, appendChild() {},
});
sandbox.setTimeout = () => {};
win.helpers.wireThreadLifecycleEvents();
win.helpers.stubThreadNavigation((id, options) => destinations.push([id, {...options}]));
const resolve = win.helpers.resolveOrReopenThread;
const batch = actions["btn-resolve-done"];
const go = id => [id, {pushHistory: true, keepWorker: false}];
let response = {};
sandbox.fetch = async () => ({ok: true, json: async () => response});
(async () => {
  const checkout = {...worker, workspace_mode: "worktree"};
  const resolved = {...checkout, status: "resolved"};
  response = {cleanup: {reason: "Pending edits"}};
  await resolve(checkout, true);
  await resolve(resolved, true);
  await resolve(resolved); // Reopen
  await resolve(other); // Sidebar action on a different thread
  assert.deepEqual(destinations, []);
  await resolve(checkout, false);
  response = {cleanup: {removed: true}};
  await resolve(resolved, true);
  await resolve({...checkout, worktree_cleaned: true});
  await resolve(peer);
  assert.deepEqual(destinations.splice(0), [go(peer.id), go(peer.id), go(peer.id), go(main.id)]);

  response = {threads: [other]};
  await batch();
  response = {threads: [worker, other]};
  const pending = batch();
  conversationPanes.worker.activeThreadId = other.id;
  await pending;
  conversationPanes.worker.activeThreadId = worker.id;
  const changedProject = resolve(worker);
  state.activeProjectId = "elsewhere";
  await changedProject;
  state.activeProjectId = main.project_id;
  const navigated = resolve(peer);
  state.projectLoadSeq++; // Another selection can leave the same coordinator mounted.
  await navigated;
  assert.deepEqual(destinations, []);
  await batch();
  state.threads = [main, worker, other]; // Missing owner falls back to the default.
  await resolve(worker);
  assert.deepEqual(destinations.splice(0), [go(peer.id), go(main.id)]);
  sandbox.fetch = async () => { throw new Error("Offline"); };
  await resolve(worker);
  await batch();
  assert.deepEqual(destinations, []);
})().catch(err => { console.error(err); process.exitCode = 1; });
""")

    def test_fork_coordinator_actions_via_node(self) -> None:
        self.run_frontend_node(r"""
const canFork = win.helpers.canForkCoordinator;
const coord = {id: "thr_sample", role: "coordinator", status: "running"};
const message = {id: "msg_example", thread_id: coord.id, status: "done"};
assert.equal(canFork(coord), true);
assert.equal(canFork(coord, message), true);
assert.equal(canFork(coord, {...message, status: "interrupted"}), true);
assert.equal(canFork(coord, {...message, status: "streaming"}), false);
assert.equal(canFork(coord, {...message, _optimistic: true}), false);
assert.equal(canFork(coord, {...message, thread_id: "thr_other"}), false);
assert.equal(canFork({...coord, role: "worker"}, message), false);
assert.equal(canFork({...coord, role: "worker"}), false);
assert.equal(canFork({...coord, status: "resolved"}), false);
assert.equal(canFork(null), false);
""")

    def test_quick_reply_requires_an_assistant_message_in_the_active_thread(self) -> None:
        self.run_frontend_node(r"""
const { canQuickReply } = win.helpers;
const message = { id: "answer", role: "assistant", thread_id: "thread" };
const thread = { id: "thread", status: "running", role: "worker" };
assert.ok(canQuickReply(thread, message));
assert.ok(!canQuickReply(thread, { ...message, role: "user" }));
assert.ok(!canQuickReply(thread, { ...message, _optimistic: true }));
assert.ok(!canQuickReply({ ...thread, status: "resolved" }, message));
assert.ok(!canQuickReply({ ...thread, worktree_cleaned: true }, message));
assert.ok(!canQuickReply({ ...thread, id: "other" }, message));
assert.ok(!canQuickReply(null, message));
""")

    def test_block_partition_quote_reply_and_date_divider_via_node(self) -> None:
        self.run_frontend_node(r"""
const ctx = { projectId: "proj_b", threadId: "thr_b" };
const lookup = new Map([["thr_worker1", { id: "thr_worker1", title: "Audit", status: "done" }]]);
const md = [
  "# Overview",
  "",
  "First paragraph with [Audit](thread://thr_worker1) and [plan.md](file:///tmp/plan.md).",
  "",
  "---",
  "",
  "- item one",
  "- item two",
  "",
  "> quoted line",
  "",
  "```js",
  "const x = 1;",
  "```",
  "",
  "| A | B |",
  "| --- | --- |",
  "| 1 | 2 |",
  "",
  "###### Footnote",
].join("\n");

markdownHtmlCache.clear();
const partitioned = renderMessageMarkdown(md, lookup, ctx, { cacheable: true, partitionBlocks: true });
const plain = renderMessageMarkdown(md, lookup, ctx, { cacheable: true, partitionBlocks: false });
assert.equal(markdownHtmlCache.size, 2);
// Repeat call hits cache without adding a duplicate entry.
assert.equal(renderMessageMarkdown(md, lookup, ctx, { cacheable: true, partitionBlocks: true }), partitioned);
assert.equal(markdownHtmlCache.size, 2);
assert.doesNotMatch(plain, /class="md-block"/);

// Verify contiguous 0..6 block indices and <hr /> kept outside .md-block.
const indices = [...partitioned.matchAll(/<div class="md-block" data-block-idx="(\d+)">/g)].map(m => Number(m[1]));
assert.deepEqual(indices, [0, 1, 2, 3, 4, 5, 6]);
assert.match(partitioned, /data-block-idx="0"><h1>Overview<\/h1><\/div>/);
assert.match(partitioned, /data-block-idx="1"><p>First paragraph with <a [^>]*class="thread-ref-link"[^>]*>.*<span [^>]*class="local-file-ref"/);
assert.match(partitioned, /<\/div><hr \/><div class="md-block" data-block-idx="2"><ul>/);
assert.match(partitioned, /data-block-idx="3"><blockquote>quoted line<\/blockquote><\/div>/);
assert.match(partitioned, /data-block-idx="4"><pre><button class="copy-code-btn"/);
assert.match(partitioned, /data-block-idx="5"><div class="md-table-wrap"><table>/);
assert.match(partitioned, /data-block-idx="6"><h6>Footnote<\/h6><\/div>/);

// Quote-reply excerpt normalization and API payload contract.
assert.equal(buildReplyExcerpt("  line one\n\n\t line   two  "), "line one line two");
assert.equal(buildReplyExcerpt("x".repeat(300), 20).length, 20);
assert.deepEqual(
  JSON.parse(JSON.stringify(buildReplyToPayload({ message_id: "msg_1", block_index: 0, excerpt: "  hello\nworld  ", author_label: "Assistant" }))),
  { message_id: "msg_1", block_index: 0, excerpt: "hello world" }
);
assert.deepEqual(
  JSON.parse(JSON.stringify(buildReplyToPayload({ message_id: "msg_2", block_index: null, excerpt: "user msg" }))),
  { message_id: "msg_2", excerpt: "user msg" }
);
assert.equal(normalizeReplyTo({ message_id: "  ", excerpt: "x" }), null);

// Selection actions stay within their own pane, including a narrow Worker.
const paneBounds = { left: 500, right: 820, top: 64, bottom: 580 };
const place = (x, y) => JSON.parse(JSON.stringify(selectionPosition(
  { left: x, right: x + 20, top: y, bottom: y + 18 }, paneBounds, 240, 40
)));
assert.deepEqual(place(510, 67), { left: 500, top: 93 });
assert.deepEqual(place(790, 260), { left: 580, top: 212 });
assert.deepEqual(place(650, 260), { left: 540, top: 212 });

// Date divider labels in EN & ZH.
const now = new Date(2026, 10, 25, 10, 30, 0).getTime();
const todayIso = new Date(2026, 10, 25, 8, 0, 0).toISOString();
const yestIso = new Date(2026, 10, 24, 21, 15, 0).toISOString();
const earlierIso = new Date(2026, 10, 12, 14, 0, 0).toISOString();
assert.notEqual(localDateKey(todayIso), localDateKey(yestIso));
i18n.setLang("en");
assert.equal(formatDateDividerLabel(todayIso, now), "Today");
assert.equal(formatDateDividerLabel(yestIso, now), "Yesterday");
assert.match(formatDateDividerLabel(earlierIso, now), /Nov\s+12/);
i18n.setLang("zh");
assert.equal(formatDateDividerLabel(todayIso, now), "今天");
assert.equal(formatDateDividerLabel(yestIso, now), "昨天");
assert.match(formatDateDividerLabel(earlierIso, now), /11/);
i18n.setLang("en");

// Consecutive worker reports crossing midnight split into separate groups so date dividers render.
const crossDayReports = groupTimelineItems([
  { id: "r1", role: "worker_report", content: "Report yesterday 1", status: "done", created_at: yestIso },
  { id: "r2", role: "worker_report", content: "Report yesterday 2", status: "done", created_at: yestIso },
  { id: "r3", role: "worker_report", content: "Report today 1", status: "done", created_at: todayIso },
  { id: "r4", role: "worker_report", content: "Report today 2", status: "done", created_at: todayIso },
], "coordinator");
assert.equal(crossDayReports.length, 2);
assert.equal(crossDayReports.map(g => g.kind).join(","), "bg_group,bg_group");
assert.equal(crossDayReports[0].items.map(x => x.m.id).join(","), "r1,r2");
assert.equal(crossDayReports[1].items.map(x => x.m.id).join(","), "r3,r4");

// KaTeX display math blocks are partitioned into .md-block[data-block-idx], and copy/quote extraction
// replaces KaTeX MathML+HTML trees with single clean TeX (never duplicating .katex-mathml + .katex-html).
const mathMd = [
  "汇总第 $k$ 组观测向量 $x_k$。",
  "",
  "$$\\text{score}_{k,n} = \\omega_k \\cdot \\langle x_k,\\ x_t(n) \\rangle$$",
  "",
  "> 引述公式：",
  "> $$E = mc^2$$",
  "",
  "1. 列表内联 $a + b$ 与块公式：",
  "   $$\\sum_{i=1}^{n} i$$",
].join("\n");
const mathPartitioned = renderMessageMarkdown(mathMd, lookup, ctx, { cacheable: true, partitionBlocks: true });
const mathIndices = [...mathPartitioned.matchAll(/<div class="md-block" data-block-idx="(\d+)">/g)].map(m => Number(m[1]));
assert.deepEqual(mathIndices, [0, 1, 2, 3]);
assert.match(mathPartitioned, /data-block-idx="1"><div class="md-math-block" data-tex="[^"]+">/);

// Lightweight HTML tree parser so extractBlockCopyText / extractBlockExcerpt run directly on real KaTeX HTML in Node.
function decodeEntities(str) {
  return str.replace(/&(?:quot|#39|lt|gt|amp);/g, m => ({
    "&quot;": '"', "&#39;": "'", "&lt;": "<", "&gt;": ">", "&amp;": "&",
  }[m]));
}
function parseHtmlTree(html) {
  const voidTags = new Set(["br", "hr", "img", "input", "meta", "link"]);
  const makeNode = (tag, attrs = {}) => ({
    nodeType: 1, tagName: tag.toUpperCase(), attrs, children: [], parentNode: null,
    classList: { contains: (c) => (attrs.class || "").split(/\s+/).includes(c) },
    getAttribute(name) { return Object.prototype.hasOwnProperty.call(this.attrs, name) ? this.attrs[name] : null; },
    get textContent() { return this.children.map(c => typeof c === "string" ? c : c.textContent).join(""); },
    append(child) {
      if (typeof child !== "string") child.parentNode = this;
      this.children.push(child);
    },
    remove() {
      if (!this.parentNode) return;
      const idx = this.parentNode.children.indexOf(this);
      if (idx >= 0) this.parentNode.children.splice(idx, 1);
      this.parentNode = null;
    },
    replaceWith(...items) {
      if (!this.parentNode) return;
      const idx = this.parentNode.children.indexOf(this);
      if (idx < 0) return;
      for (const it of items) { if (typeof it !== "string") it.parentNode = this.parentNode; }
      this.parentNode.children.splice(idx, 1, ...items);
      this.parentNode = null;
    },
    cloneNode() {
      const copy = makeNode(this.tagName, { ...this.attrs });
      for (const ch of this.children) copy.append(typeof ch === "string" ? ch : ch.cloneNode(true));
      return copy;
    },
    matchesSimple(sel) {
      if (sel.startsWith(".")) return this.classList.contains(sel.slice(1));
      const attrMatch = sel.match(/^([a-z0-9-]+)\[([a-z0-9-]+)="([^"]*)"\]$/i);
      if (attrMatch) return this.tagName === attrMatch[1].toUpperCase() && this.getAttribute(attrMatch[2]) === attrMatch[3];
      return this.tagName === sel.toUpperCase();
    },
    querySelectorAll(selector) {
      const out = [];
      const parts = selector.split(",").map(s => s.trim());
      const walk = (node) => {
        for (const ch of node.children) {
          if (typeof ch === "string") continue;
          for (const part of parts) {
            if (part.startsWith(":scope >")) continue;
            if (ch.matchesSimple(part)) { out.push(ch); break; }
          }
          walk(ch);
        }
      };
      walk(this);
      return out;
    },
    querySelector(selector) {
      if (selector === ":scope > pre > code") {
        const pre = this.children.find(c => typeof c !== "string" && c.tagName === "PRE");
        return pre?.children.find(c => typeof c !== "string" && c.tagName === "CODE") || null;
      }
      return this.querySelectorAll(selector)[0] || null;
    },
  });
  const root = makeNode("div");
  const stack = [root];
  const tokenRe = /<(\/?)([a-zA-Z0-9:-]+)([^>]*?)(\/?)>|([^<]+)/g;
  let m;
  while ((m = tokenRe.exec(html)) !== null) {
    if (m[5] !== undefined) {
      stack[stack.length - 1].append(decodeEntities(m[5]));
    } else if (m[1] === "/") {
      const closeTag = m[2].toUpperCase();
      while (stack.length > 1 && stack[stack.length - 1].tagName !== closeTag) stack.pop();
      if (stack.length > 1) stack.pop();
    } else {
      const tag = m[2];
      const attrs = {};
      const attrRe = /([a-zA-Z0-9:-]+)(?:="([^"]*)")?/g;
      let am;
      while ((am = attrRe.exec(m[3])) !== null) attrs[am[1]] = decodeEntities(am[2] ?? "");
      const el = makeNode(tag, attrs);
      stack[stack.length - 1].append(el);
      if (!m[4] && !voidTags.has(tag.toLowerCase())) stack.push(el);
    }
  }
  return root;
}

const tree = parseHtmlTree(mathPartitioned);
const mdBlocks = tree.querySelectorAll(".md-block");
assert.equal(mdBlocks.length, 4);
assert.equal(extractBlockCopyText(mdBlocks[0]), "汇总第 $k$ 组观测向量 $x_k$。");
assert.equal(extractBlockExcerpt(mdBlocks[0]), "汇总第 $k$ 组观测向量 $x_k$。");
assert.equal(extractBlockCopyText(mdBlocks[1]), "$$\\text{score}_{k,n} = \\omega_k \\cdot \\langle x_k,\\ x_t(n) \\rangle$$");
assert.equal(extractBlockExcerpt(mdBlocks[1]), "$$\\text{score}_{k,n} = \\omega_k \\cdot \\langle x_k,\\ x_t(n) \\rangle$$");
assert.equal(extractBlockCopyText(mdBlocks[2]), "引述公式：\n$$E = mc^2$$");
assert.equal(extractBlockExcerpt(mdBlocks[2]), "引述公式： $$E = mc^2$$");
assert.equal(extractBlockCopyText(mdBlocks[3]), "列表内联 $a + b$ 与块公式： $$\\sum_{i=1}^{n} i$$");

// Fallback when no data-tex and no TeX annotation exist: reads .katex-html only (never .katex-mathml + .katex-html).
const fallbackTree = parseHtmlTree(
  '<div class="md-block"><p>Check <span class="md-math-inline"><span class="katex">'
  + '<span class="katex-mathml"><math>x+y</math></span><span class="katex-html">x + y</span>'
  + '</span></span> done</p></div>'
);
assert.equal(extractBlockCopyText(fallbackTree.querySelector(".md-block")), "Check x + y done");
""")
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        css = frontend_source("css")
        self.assertIn('id="composer-reply-bar" class="composer-reply-bar hidden"', html)
        for selector in (
            ".date-divider {",
            ".md-body .md-block {",
            ".block-hover-bar {",
            ".block-more-menu {",
            ".msg-reply-quote {",
            ".reply-jump-flash",
            ".composer-reply-bar {",
            ".queue-reply-hint {",
        ):
            self.assertIn(selector, css)
        self.assertRegex(css, r"(?m)^\.date-divider\s*\{[^}]*flex-shrink:\s*0\s*;")
        self.assertRegex(css, r"(?m)^\.composer-reply-bar\s*\{[^}]*flex-shrink:\s*0\s*;")

    def test_frontend_markdown_web_urls_via_node(self) -> None:
        self.run_frontend_node(r"""
const base = "https://example.com";
const guide = base + "/blogs/a-guide";
const balanced = base + "/a_(b)";
const attrs = 'target="_blank" rel="noopener noreferrer"';
const link = url => `<a href="${url}" ${attrs}>${url}</a>`;
const chip = url => `<a class="md-code-link" href="${url}" ${attrs}><code>${url}</code></a>`;
for (const context of [undefined, { external: true }]) {
  const render = text => renderMarkdown(text, undefined, context);
  assert.equal(render("`" + guide + "`"), "<p>" + chip(guide) + "</p>");
  assert.equal(render("` " + balanced + " `"), "<p>" + chip(balanced) + "</p>");
  assert.equal(render("`curl " + base + "`"), "<p><code>curl " + base + "</code></p>");
  assert.equal(render("看这里 " + base + "/zh/guide（已同步）"),
    "<p>看这里 " + link(base + "/zh/guide") + "（已同步）</p>");
  assert.equal(render("See " + balanced + "."), "<p>See " + link(balanced) + ".</p>");
  assert.equal(render("**" + base + "**"), "<p><strong>" + link(base) + "</strong></p>");
  assert.equal(render("*" + base + "*"), "<p><em>" + link(base) + "</em></p>");
  assert.equal(render("「" + base + "」"), "<p>「" + link(base) + "」</p>");
  assert.equal(render("『" + base + "』—" + guide + "…"), "<p>『" + link(base) + "』—" + link(guide) + "…</p>");
  for (const marker of ["~~", "__"]) {
    assert.equal(render(marker + base + marker), "<p>" + marker + link(base) + marker + "</p>");
  }
  const starred = base + "/a_b*c*";
  assert.equal(render("**" + starred + "**."), "<p><strong>" + link(starred) + "</strong>.</p>");
  for (const suffix of ".,;:!?。，；：！？、)]}）】》") {
    assert.equal(render(balanced + suffix), "<p>" + link(balanced) + suffix + "</p>");
  }
  for (const url of ["http://example.com/a", starred, base + "/a_(b_(c))"]) {
    assert.equal(render(url), "<p>" + link(url) + "</p>");
  }
  const query = base + "/?a=1&b=2";
  const escaped = base + "/?a=1&amp;b=2";
  assert.equal(render(query + " `" + query + "`"), "<p>" + link(escaped) + " " + chip(escaped) + "</p>");
  assert.doesNotMatch(render(base + '/"onclick="alert(1)<img>'), / onclick=|<img>/);
  for (const text of ["javascript:alert(1)", "file:///tmp/a", "data:text/plain,a", "//example.com/a", "/tmp/a"]) {
    assert.doesNotMatch(render(text + " `" + text + "`"), /<a\b|data-preview-path/);
  }
  for (const tail of ["(", ")", " x", '"', "'", "<", ">"]) {
    assert.doesNotMatch(render("`" + base + tail + "`"), /<a\b/);
  }
  const fenced = render("```sh\n" + base + "\n```");
  assert.match(fenced, /<pre>.*<code class="lang-sh">https:\/\/example.com\n<\/code><\/pre>/);
  assert.doesNotMatch(fenced, /<a\b/);
  for (const label of ["code", base]) {
    assert.equal(render("[`" + label + "`](" + guide + ")"),
      `<p><a href="${guide}" ${attrs}><code>${label}</code></a></p>`);
  }
  assert.doesNotMatch(render("$\\text{" + base + "}$"), /<a\b/);
}
assert.doesNotMatch(renderMarkdown("![" + base + "](" + guide + ")", undefined, {external: true}), /<a\b/);
""")

    def test_frontend_markdown_thematic_breaks_via_node(self) -> None:
        self.run_frontend_node(r"""
for (const line of ["---", "***", "___", "  - - - -", "* \t* *", "_ _ _ "]) {
  assert.equal(renderMarkdown(line), "<hr />", line);
}
for (const line of ["--", "-_*", "    ---", "--- more", "`---`"]) {
  assert.doesNotMatch(renderMarkdown(line), /<hr\b/, line);
}
assert.equal(renderMarkdown("Paragraph\n***\nFollowing"), "<p>Paragraph</p><hr /><p>Following</p>");
assert.equal(renderMarkdown("Title\n---\nFollowing"), "<h2>Title</h2><p>Following</p>");
assert.equal(renderMarkdown("- First\n* * *\n- Second"),
  "<ul><li>First</li></ul><hr /><ul><li>Second</li></ul>");
assert.equal(renderMarkdown("1. First\n   * * *\n2. Second"),
  "<ol><li>First<hr /></li><li>Second</li></ol>");
assert.equal(renderMarkdown("- Parent\n  - First\n  * * *\n  - Second"),
  "<ul><li>Parent<ul><li>First</li></ul><hr /><ul><li>Second</li></ul></li></ul>");
assert.match(renderMarkdown("| Item | State |\n| --- | --- |\n| One | Ready |"),
  /<table><thead><tr><th>Item<\/th><th>State<\/th><\/tr><\/thead><tbody>.*<td>Ready<\/td>/);
for (const fence of ["```", "~~~", "````"]) {
  const fenced = renderMarkdown(fence + "text\n---\n***\n___\n" + fence + "\n\n---");
  assert.match(fenced, /<code class="lang-text">---\n\*\*\*\n___\n<\/code><\/pre><hr \/>$/);
}
assert.match(renderMarkdown("~~~~text title=example\n~~~\n---\n~~~~~\n***"),
  /<code class="lang-text">~~~\n---\n<\/code><\/pre><hr \/>$/);
for (const [prefix, continuation] of [["- ", "  "], ["> ", "> "]]) {
  const nested = renderMarkdown(prefix + "```text\n" + continuation + "---\n" + continuation + "```\nAfter");
  assert.doesNotMatch(nested, /<hr\b/);
  assert.match(nested, /<code class="lang-text">[^<]*---[^<]*<\/code><\/pre><p>After<\/p>$/);
}
""")

    def test_frontend_markdown_tables_via_node(self) -> None:
        self.run_frontend_node(r"""
const wrapper = '<div class="md-table-wrap"><table>';
const section = "| Item | Size | Limit |\n| :--- | :---: | ---: |\n| A | 1000*1360 | 555*813 |";
const source = "**Section one**\n" + section + "\nSection two\n" + section;
const html = renderMarkdown(source);
assert.equal(html.split(wrapper).length - 1, 2);
assert.ok(html.startsWith("<p><strong>Section one</strong></p>" + wrapper));
assert.ok(html.includes("</table></div><p>Section two</p>" + wrapper));
assert.doesNotMatch(html, /\| :---|<em>|style=/);
assert.ok(html.includes('<th class="md-align-left">Item</th><th class="md-align-center">Size</th><th class="md-align-right">Limit</th>'));
assert.ok(html.includes('<td class="md-align-left">A</td><td class="md-align-center">1000*1360</td><td class="md-align-right">555*813</td>'));

const cached = (partitionBlocks) => renderMessageMarkdown(source, null, null, { partitionBlocks });
assert.equal(cached(false), html);
const partitioned = cached(true);
for (const idx of [1, 3]) {
  assert.ok(partitioned.includes(`<div class="md-block" data-block-idx="${idx}">` + wrapper));
}
assert.equal(cached(true), partitioned);
assert.equal(cached(false), html);

const bare = "A | B\n--- | ---\n1 | 2";
const single = "| H |\n| --- |\n| V |";
assert.ok(renderMarkdown(single).includes("<thead><tr><th>H</th></tr></thead><tbody><tr><td>V</td></tr></tbody>"));
assert.ok(renderMarkdown(bare).includes("<tr><td>1</td><td>2</td></tr>"));
assert.ok(renderMarkdown(bare + "\n| short |\nx | y | excess").includes(
  "<tr><td>short</td><td></td></tr><tr><td>x</td><td>y</td></tr>"));
assert.ok(renderMarkdown("A \\| B | C\n- | -\na \\| b | `a | b`\nx | y\\|").includes(
  "<th>A | B</th><th>C</th></tr></thead><tbody><tr><td>a | b</td><td><code>a | b</code></td></tr><tr><td>x</td><td>y|</td>"));
for (const delimiter of ["| --- |", "--- | --- | ---", ": | ---", "--- || ---", "--- | - -"]) {
  assert.doesNotMatch(renderMarkdown("A | B\n" + delimiter), /<table>/, delimiter);
}
assert.ok(renderMarkdown("- First\n" + bare).startsWith("<ul><li>First</li></ul>" + wrapper));
for (const after of ["# Title | More", "Next paragraph", "- option A | B", "1. A | B",
                     "> Quote | More", "---", "$$ |x| $$", single, "\nX | Y"]) {
  assert.equal(renderMarkdown(bare + "\n" + after), renderMarkdown(bare) + renderMarkdown(after), after);
}
""")

    def test_frontend_markdown_nested_lists_and_checkboxes_via_node(self) -> None:
        self.run_frontend_node(r"""
assert.equal(
  renderMarkdown("Intro\n+ first\n  3. ordered\n     * child\n  4. next\n  + sibling\n- last\n\n1. different\n  + nested\n\nOutro"),
  "<p>Intro</p><ul><li>first<ol start=\"3\"><li>ordered<ul><li>child</li></ul></li>"
    + "<li>next</li></ol><ul><li>sibling</li></ul></li><li>last</li></ul>"
    + "<ol><li>different<ul><li>nested</li></ul></li></ol><p>Outro</p>"
);
assert.equal(renderMarkdown("# "), "<p># </p>");
assert.equal(renderMarkdown("- ***Both***"), "<ul><li><strong><em>Both</em></strong></li></ul>");
const checkbox = '<li class="md-task-item"><input type="checkbox" disabled';
assert.equal(
  renderMarkdown("- [ ] todo\n  * [X] done\n  + [x] finished\n* [x] top"),
  `<ul>${checkbox}>todo<ul>${checkbox} checked>done</li>${checkbox} checked>finished</li></ul></li>`
    + `${checkbox} checked>top</li></ul>`
);
const xss = renderMarkdown("- parent\n  - [x] <img src=x onerror=alert(1)> [unsafe](javascript:alert(1))\n  + <script>alert(1)</script>");
assert.match(xss, /&lt;img /);
assert.match(xss, /&lt;script&gt;/);
assert.doesNotMatch(xss, /<(?:img|script)\b|href="javascript:/i);
assert.match(renderMarkdown("> Quote\n\n## Heading\n\n```js\n- [x] code\n```"), /<blockquote>Quote<\/blockquote><h2>Heading<\/h2><pre>.*<code class="lang-js">- \[x\] code/);
""")

    def test_composer_markdown_shortcuts_via_node(self) -> None:
        self.run_frontend_node(r"""
function apply(value, edit) {
  assert.equal(typeof edit, "object", JSON.stringify({ value, edit }));
  return [value.slice(0, edit.from) + edit.text + value.slice(edit.to), edit.start, edit.end];
}
const key = (value, event, start = value.length, end = start, running = false) =>
  composerKeyAction(event, running, { value, selectionStart: start, selectionEnd: end });
const press = (value, event, start, end) => apply(value, key(value, event, start, end));
for (const shiftKey of [false, true]) {
  for (const [draft, next] of [
    ["- first", "- "], ["  * first", "  * "], ["+ first", "+ "],
    ["  1. first", "  2. "], ["099. first", "100. "], ["- [x] done", "- [ ] "], ["* [X] done", "* [ ] "],
  ]) {
    const value = draft + "\n" + next;
    assert.deepEqual(press(draft, { key: "Enter", shiftKey }), [value, value.length, value.length]);
  }
  for (const draft of ["- ", "  2. ", "- [ ] ", "* [x]"]) {
    assert.deepEqual(press(draft, { key: "Enter", shiftKey }), ["", 0, 0]);
    assert.deepEqual(press(draft, { key: "Backspace" }), ["", 0, 0]);
  }
}
assert.deepEqual(press("- first\n  - \n- last", { key: "Enter" }, 12), ["- first\n\n- last", 8, 8]);
assert.deepEqual(press("- item", { key: "Enter" }, 4), ["- it\n- em", 7, 7]);
assert.equal(key("- x", { key: "Backspace" }, 2), null);
assert.equal(key("plain", { key: "Enter" }), "auto");
assert.equal(key("plain", { key: "Enter" }, 5, 5, true), "queue");
assert.equal(key("plain", { key: "Enter", shiftKey: true }), null);
assert.equal(key("- item", { key: "Enter", ctrlKey: true }), "auto");
assert.equal(key("- item", { key: "Enter", metaKey: true }, 6, 6, true), "steer");
assert.equal(key("- item", { key: "Enter", isComposing: true }), null);
assert.equal(key("- item", { key: "Enter", keyCode: 229 }), null);
assert.equal(key("", { key: "ArrowUp" }), "recall");
const startFence = "```js";
const open = startFence + "\n- sample";
const closed = open + "\n```";
assert.deepEqual(press(startFence, { key: "Enter" }), [startFence + "\n", 6, 6]);
assert.deepEqual(press(open, { key: "Enter" }), [open + "\n", open.length + 1, open.length + 1]);
assert.deepEqual(press(open, { key: "Tab" }), [startFence + "\n  - sample", open.length + 2, open.length + 2]);
assert.equal(key(open, { key: "Enter", ctrlKey: true }, open.length, open.length, true), "steer");
assert.equal(key(closed, { key: "Enter" }), "auto");
const tildeOpen = "~~~~text\n~~~\n---";
assert.deepEqual(press(tildeOpen, { key: "Enter" }), [tildeOpen + "\n", tildeOpen.length + 1, tildeOpen.length + 1]);
assert.equal(key(tildeOpen + "\n~~~~", { key: "Enter" }), "auto");
assert.equal(key("* * *", { key: "Enter", shiftKey: true }), null);
assert.equal(key("plain ```", { key: "Enter" }), "auto");
assert.equal(key("plain", { key: "Tab" }), null);
assert.equal(key("plain", { key: "Tab", shiftKey: true }), null);
assert.deepEqual(press("- ", { key: "Tab" }), ["  - ", 4, 4]);
assert.deepEqual(press(" - ", { key: "Tab", shiftKey: true }), ["- ", 2, 2]);
const multiline = "- one\n  + two\n- outside";
const indented = "  - one\n    + two\n- outside";
assert.deepEqual(press(multiline, { key: "Tab" }, 0, 14), [indented, 2, 18]);
assert.deepEqual(press(indented, { key: "Tab", shiftKey: true }, 2, 18), [multiline, 0, 14]);
for (const [shortcut, marker] of [["b", "**"], ["i", "*"], ["e", "`"]]) {
  const formatted = marker + "word" + marker;
  const selection = [marker.length, 4 + marker.length];
  assert.deepEqual(press("word", { key: shortcut, ctrlKey: true }, 0, 4), [formatted, ...selection]);
  assert.deepEqual(press(formatted, { key: shortcut, metaKey: true }, ...selection), ["word", 0, 4]);
  assert.deepEqual(press(formatted, { key: shortcut, ctrlKey: true }, 0, formatted.length), ["word", 0, 4]);
  assert.deepEqual(press("", { key: shortcut, ctrlKey: true }), [marker + marker, marker.length, marker.length]);
}
const indentedDraft = "\n  - first\n  - second\n    - nested\n\n  Plain paragraph";
const outgoing = composerMessageContent(indentedDraft);
assert.equal(outgoing, "- first\n- second\n  - nested\n\n  Plain paragraph");
assert.equal(renderMarkdown(outgoing), renderMarkdown(indentedDraft));
const bullet = { key: "*", code: "Digit8", shiftKey: true, ctrlKey: true };
const number = { key: "&", code: "Digit7", shiftKey: true, metaKey: true };
assert.deepEqual(press("one\ntwo", bullet, 0, 7), ["- one\n- two", 2, 11]);
assert.deepEqual(press("- one\n+ two", bullet, 2, 11), ["one\ntwo", 0, 7]);
assert.deepEqual(press("one\ntwo", number, 0, 7), ["1. one\n2. two", 3, 13]);
assert.deepEqual(press("1. one\n2. two", number, 3, 13), ["one\ntwo", 0, 7]);
assert.deepEqual(apply("  - item", composerMarkdownEdit("  - item", 8, 8, "task")), ["  - [ ] item", 12, 12]);
""")

    def test_frontend_markdown_math_rendering_via_node(self) -> None:
        self.run_frontend_node(r"""
const count = (html, needle) => html.split(needle).length - 1;

// 1. Example weather observations (inline CJK adjacency, underscores, inline code, display blocks)
const s1 = renderMarkdown("汇总第 $k$ 组的温度和降水，为第 $k$ 组生成观测向量 $x_k$。");
assert.equal(count(s1, 'class="md-math-inline"'), 3, s1);
assert.equal(count(s1, 'class="katex"'), 3, s1);
assert.ok(!s1.includes("<em>"), s1);
assert.ok(!s1.includes("katex-error"), s1);
assert.ok(s1.includes("汇总第 ") && s1.includes("。"), s1);

const s2 = renderMarkdown("把参考向量 $x_k$ 和 `sample` 里的观测向量 $x_t(n)$ 都做 L2 归一化");
assert.equal(count(s2, 'class="md-math-inline"'), 2, s2);
assert.ok(s2.includes("<code>sample</code>"), s2);
assert.ok(!s2.includes("<em>"), s2);
assert.ok(!s2.includes("katex-error"), s2);

const s3 = renderMarkdown("这样就能看出第 $k$ 组观测的得分变化（评分表 `sample_scores`）。");
assert.equal(count(s3, 'class="md-math-inline"'), 1, s3);
assert.ok(s3.includes("<code>sample_scores</code>"), s3);

const sTightCjk = renderMarkdown("第$k$组向量$x_k$。");
assert.equal(count(sTightCjk, 'class="md-math-inline"'), 2, sTightCjk);

const d1 = renderMarkdown("$$\\text{score}_{k,n} = \\omega_k \\cdot \\langle x_k,\\ x_t(n) \\rangle$$");
assert.match(d1, /^<div class="md-math-block" data-tex="[^"]+">/, d1);
assert.ok(d1.includes('class="katex-display"'), d1);
assert.ok(!d1.includes("<p>"), d1);
assert.ok(!d1.includes("katex-error"), d1);

const d2 = renderMarkdown("$$a_n \\leftarrow a_n + \\sum_k \\text{score}_{k,n} \\cdot p_k \\cdot \\text{sample\\_weight}_k$$");
assert.match(d2, /^<div class="md-math-block" data-tex="[^"]+">/, d2);
assert.ok(d2.includes('class="katex-display"'), d2);
assert.ok(!d2.includes("katex-error"), d2);

// Standalone display math terminates preceding paragraph and precedes following text without blank lines
const stacked = renderMarkdown([
  "先算加权得分：",
  "$$\\text{score}_{k,n} = \\omega_k \\cdot \\langle x_k,\\ x_t(n) \\rangle$$",
  "这样就能看出第 $k$ 组观测的得分变化。",
].join("\n"));
assert.match(stacked, /^<p>先算加权得分：<\/p><div class="md-math-block" data-tex="[^"]+">[\s\S]+<\/div><p>这样就能看出第 <span class="md-math-inline">/, stacked);

// 2. Multi-line $$...$$, single/multi-line \[...\], and \(...\)
const multiDollar = renderMarkdown("$$\n\\begin{aligned}\na &= b + c \\\\\nd &= e + f\n\\end{aligned}\n$$");
assert.match(multiDollar, /^<div class="md-math-block" data-tex="[^"]+">/, multiDollar);
assert.ok(multiDollar.includes('class="katex-display"'), multiDollar);
assert.ok(!multiDollar.includes("katex-error"), multiDollar);

const bracketSingle = renderMarkdown("\\[E = mc^2\\]");
assert.match(bracketSingle, /^<div class="md-math-block" data-tex="E = mc\^2">/, bracketSingle);
assert.ok(bracketSingle.includes('class="katex-display"'), bracketSingle);

const bracketMulti = renderMarkdown("\\[\n\\sum_{i=1}^{n} i = \\frac{n(n+1)}{2}\n\\]");
assert.match(bracketMulti, /^<div class="md-math-block" data-tex="[^"]+">/, bracketMulti);
assert.ok(bracketMulti.includes('class="katex-display"'), bracketMulti);
assert.ok(!bracketMulti.includes("katex-error"), bracketMulti);

const parenInline = renderMarkdown("特征\\( f_k \\)和 \\(x + y\\)。");
assert.equal(count(parenInline, 'class="md-math-inline"'), 2, parenInline);
assert.ok(!parenInline.includes("katex-error"), parenInline);

// 3. Display math inside blockquotes and lists
const quoted = renderMarkdown("> Intro\n> $$\n> x^2 + y^2 = z^2\n> $$\n> Outro");
assert.match(quoted, /^<blockquote>Intro<div class="md-math-block" data-tex="x\^2 \+ y\^2 = z\^2">[\s\S]+<\/div>Outro<\/blockquote>$/, quoted);

const listed = renderMarkdown("1. First step:\n   $$\n   a + b = c\n   $$\n2. Second step: $f_k$");
assert.equal(count(listed, "<ol>"), 1, listed);
assert.equal(count(listed, "<li>"), 2, listed);
assert.ok(listed.includes('<div class="md-math-block" data-tex="a + b = c">'), listed);
assert.equal(count(listed, 'class="md-math-inline"'), 1, listed);

const listDirect = renderMarkdown("- $$\\alpha + \\beta$$\n- next");
assert.equal(count(listDirect, "<ul>"), 1, listDirect);
assert.ok(listDirect.includes('<div class="md-math-block" data-tex="\\alpha + \\beta">'), listDirect);

const nestedListParentMath = renderMarkdown("- parent\n  - child\n  $$x$$\n- next");
assert.equal(count(nestedListParentMath, "<ul>"), 2, nestedListParentMath);
assert.match(nestedListParentMath, /^<ul><li>parent<ul><li>child<\/li><\/ul><div class="md-math-block" data-tex="x">[\s\S]+<\/div><\/li><li>next<\/li><\/ul>$/, nestedListParentMath);

const unclosedListMathNoSwallow = renderMarkdown("- $$\n- next\n\n$$");
assert.ok(!unclosedListMathNoSwallow.includes("katex"), unclosedListMathNoSwallow);
assert.ok(unclosedListMathNoSwallow.includes("<li>next</li>"), unclosedListMathNoSwallow);

// 4. Markdown protection order: *, _, <, >, [x](y) inside math; code spans/blocks & URL links protected
const ops = renderMarkdown("**粗体中的 $a * b * c$ 和 $a < b > c$** 与 $f[x](y)$");
assert.ok(ops.includes("<strong>"), ops);
assert.ok(!ops.includes("<em>"), ops);
assert.equal(count(ops, 'class="md-math-inline"'), 3, ops);
assert.ok(!ops.includes("katex-error"), ops);

const urlDollar = renderMarkdown("See [pricing](https://example.com/$a/$b) and $x^2$.");
assert.ok(urlDollar.includes('href="https://example.com/$a/$b"'), urlDollar);
assert.equal(count(urlDollar, 'class="md-math-inline"'), 1, urlDollar);

const codeUntouched = renderMarkdown("Shell `$HOME`, display `$$x^2$$`, paren `\\(x\\)`\n\n```tex\n$$a + b$$\n$f_k$\n```");
assert.ok(!codeUntouched.includes("katex"), codeUntouched);
assert.ok(codeUntouched.includes("<code>$HOME</code>"), codeUntouched);
assert.ok(codeUntouched.includes("<code>$$x^2$$</code>"), codeUntouched);
assert.ok(codeUntouched.includes("<code>\\(x\\)</code>"), codeUntouched);

const unclosedBeforeProtected = renderMarkdown("Cost is $5 and `foo`$ plus $5 (see [link](https://example.com/$a))");
assert.ok(!unclosedBeforeProtected.includes("katex"), unclosedBeforeProtected);
assert.ok(unclosedBeforeProtected.includes("<code>foo</code>"), unclosedBeforeProtected);
assert.ok(unclosedBeforeProtected.includes('href="https://example.com/$a"'), unclosedBeforeProtected);

// 5. Currency & shell-var safety
for (const literalCase of [
  "$5",
  "$100",
  "$5 to $10",
  "$10-$20",
  "a $ b $ c",
  "foo$bar$baz",
  "$HOME and $PATH",
  "echo $HOME:$PATH",
  "https://example.org/$a/$b",
]) {
  const rendered = renderMarkdown(literalCase);
  assert.ok(!rendered.includes("katex"), `${literalCase} must not render as math: ${rendered}`);
  assert.ok(rendered.includes(literalCase), `${literalCase} text altered: ${rendered}`);
}
const escapedDollar = renderMarkdown("Price is \\$5 to \\$100 today.");
assert.ok(!escapedDollar.includes("katex"), escapedDollar);
assert.equal(escapedDollar, "<p>Price is $5 to $100 today.</p>");

const mixedCurrencyAndMath = renderMarkdown("It costs $5 and $x = 1$.");
assert.equal(count(mixedCurrencyAndMath, 'class="md-math-inline"'), 1, mixedCurrencyAndMath);
assert.ok(mixedCurrencyAndMath.includes("It costs $5 and "), mixedCurrencyAndMath);

const cjkCurrencyBeforeMath = renderMarkdown("价格$5，折后$4.50，另加$x$元");
assert.equal(count(cjkCurrencyBeforeMath, 'class="md-math-inline"'), 1, cjkCurrencyBeforeMath);
assert.ok(cjkCurrencyBeforeMath.includes("价格$5，折后$4.50，另加"), cjkCurrencyBeforeMath);
assert.ok(cjkCurrencyBeforeMath.includes("元</p>"), cjkCurrencyBeforeMath);

// 6. Streaming unclosed delimiters remain literal without breaking surrounding Markdown
for (const partial of [
  "**bold** and $x + y",
  "**bold** and $$x + y",
  "**bold**\n$$\na + b",
  "**bold** and \\(x + y",
  "**bold**\n\\[\na + b",
]) {
  const rendered = renderMarkdown(partial);
  assert.ok(!rendered.includes("katex"), `Unclosed streaming math rendered: ${partial} -> ${rendered}`);
  assert.ok(rendered.includes("<strong>bold</strong>"), `Surrounding markdown broke: ${partial} -> ${rendered}`);
}

// 7. Malformed LaTeX degrades cleanly & XSS macros are blocked
const malformed = renderMarkdown("$\\frac{1}{$");
assert.ok(malformed.includes("katex-error"), malformed);

const xssMath = renderMarkdown("$\\href{javascript:alert(1)}{click}$ and $\\url{javascript:alert(1)}$ and $$\"'><img src=x onerror=alert(1)>$$");
assert.ok(!/<a\b/i.test(xssMath), xssMath);
assert.ok(!/\bhref=/i.test(xssMath), xssMath);
assert.ok(!/<img\b/i.test(xssMath), xssMath);
assert.ok(xssMath.includes('data-tex="&quot;&#39;&gt;&lt;img src=x onerror=alert(1)&gt;"'), xssMath);
""")

    def test_thread_status_indicators_via_node(self) -> None:
        self.run_frontend_node(r"""
const render = thread => renderMessageMarkdown("[Review](thread://thr_review)",
  new Map([["thr_review", {title: "Review", ...thread}]]));
const pending = {owner: "user", status: "pending"};
for (const [thread, status, labelKey = status] of [
  [{status: "done"}, "done"],
  [{status: "done", is_running: true}, "running"],
  [{status: "running", pending_request: pending, role: "coordinator"}, "waiting_user"],
  [{status: "waiting_user", is_running: true}, "waiting_user"],
  [{status: "waiting_user", role: "worker", pending_request: { ...pending, owner: "coordinator" }}, "idle"],
  [{status: "running", pending_request: {...pending, status: "answering"}}, "running"],
  [{status: "resolved", is_running: true, pending_request: pending}, "resolved"],
  [{status: "idle", last_turn_status: "interrupted"}, "interrupted"],
  [{status: "idle", role: "coordinator", last_turn_status: "done"}, "done", "turnFinished"],
  [{status: "done", role: "coordinator"}, "done", "turnFinished"],
  [{status: "idle"}, "idle"],
  [{status: "error"}, "error"],
]) {
  const html = render(thread);
  assert.ok(html.includes('class="status-dot ' + status + '"'), html);
  assert.ok(html.includes('aria-label="' + i18n.t("status." + labelKey) + '"'), html);
  assert.equal((html.match(/class="work-orb-dot /g) || []).length, status === "running" ? 2 : 0, html);
  if (status === "running") assert.match(html, /<svg class="work-orb-svg"[^>]*aria-hidden="true"/);
}
""")

    def test_markdown_memoization_cache_via_node(self) -> None:
        self.run_frontend_node(r"""
markdownHtmlCache.clear();
const ctxA = { projectId: "proj_a", threadId: "thr_coord_a" };
const ctxB = { projectId: "proj_b", threadId: "thr_coord_b" };
const lookupRunning = new Map([["thr_worker1", { id: "thr_worker1", title: "Audit", status: "running" }]]);
const lookupDone = new Map([["thr_worker1", { id: "thr_worker1", title: "Audit", status: "done" }]]);

// Streaming messages are never stored in the LRU cache.
const streamingHtml = renderMessageMarkdown("**live** stream", lookupRunning, ctxA, { cacheable: false });
assert.equal(streamingHtml, "<p><strong>live</strong> stream</p>");
assert.equal(markdownHtmlCache.size, 0);

// Completed messages populate the cache and hit on repeat calls.
const plainHtml1 = renderMessageMarkdown("## Heading\n\n**bold** text", lookupRunning, ctxA, { cacheable: true });
assert.equal(markdownHtmlCache.size, 1);
const plainHtml2 = renderMessageMarkdown("## Heading\n\n**bold** text", lookupDone, ctxA, { cacheable: true });
assert.equal(plainHtml2, plainHtml1);
assert.equal(markdownHtmlCache.size, 1); // Messages without thr_ stay cached across thread status updates!

// Messages with thread references key off the thread lookup signature so status/title stays fresh.
const refRunning = renderMessageMarkdown("See [Audit](thread://thr_worker1)", lookupRunning, ctxA, { cacheable: true });
const refDone = renderMessageMarkdown("See [Audit](thread://thr_worker1)", lookupDone, ctxA, { cacheable: true });
assert.match(refRunning, /status-dot running/);
assert.match(refDone, /status-dot done/);
assert.notEqual(refRunning, refDone);
assert.equal(markdownHtmlCache.size, 3);

// Switching back to a previous lookup signature hits the cache without creating a duplicate entry.
assert.equal(renderMessageMarkdown("See [Audit](thread://thr_worker1)", lookupRunning, ctxA, { cacheable: true }), refRunning);
assert.equal(markdownHtmlCache.size, 3);

// Switching language invalidates copy button labels cleanly.
i18n.setLang("en");
const codeEn = renderMessageMarkdown("```js\n1+1\n```", lookupDone, ctxA, { cacheable: true });
i18n.setLang("zh");
const codeZh = renderMessageMarkdown("```js\n1+1\n```", lookupDone, ctxA, { cacheable: true });
assert.notEqual(codeEn, codeZh);
assert.match(codeZh, />复制<\/button>/);
i18n.setLang("en");

// LRU cache stays strictly bounded at 400 entries.
markdownHtmlCache.clear();
for (let i = 0; i < 425; i++) {
  renderMessageMarkdown(`Message #${i} with **markdown**`, lookupDone, ctxB, { cacheable: true });
}
assert.equal(markdownHtmlCache.size, 400);
""")

    def test_frontend_markdown_xss_and_merge_helpers_via_node(self) -> None:
        """Execute pure helper functions extracted from the frontend bundle in Node.js to prevent UI regressions."""
        # Extract pure helper functions via a tiny sandbox harness in Node
        harness = r"""
const fs = require("fs");
const src = [1, 3].map(i => fs.readFileSync(process.argv[i], "utf8")).join("\n");
const i18n = require(process.argv[2]);
i18n.setLang("en");
const tr = (key, vars) => i18n.t(key, vars);

function extractFn(name) {
  const start = src.indexOf(`function ${name}(`);
  if (start < 0) throw new Error(`Missing function ${name}`);
  let depth = 0, i = src.indexOf("{", start);
  for (; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}") {
      depth--;
      if (depth === 0) return src.slice(start, i + 1);
    }
  }
  throw new Error(`Unclosed function ${name}`);
}

const rankMatch = src.match(/const STATUS_RANK = \{[^}]+\};/);
if (!rankMatch) throw new Error("Missing STATUS_RANK");

const state = {
  chat: { threads: [] },
  threads: [{ id: "thr_abc123", title: "Rewrite C", status: "done" }],
  draftsByThread: {},
  submittedDrafts: new Map(),
  dismissedSlashDrafts: new Map(),
  queueByThread: {},
  busyComposers: new Set(),
  runtimePatches: new Set(),
  uploadsInFlight: {},
};
const storage = new Map();
const localStorage = {
  get length() { return storage.size; },
  key: (idx) => Array.from(storage.keys())[idx],
  getItem: (key) => storage.get(key) ?? null,
  setItem: (key, value) => storage.set(key, value),
  removeItem: (key) => storage.delete(key),
};
let now = 0, browserNow;
const liveContentSizes = new WeakMap();
const nodes = {
  "composer-queue": { id: "composer-queue", classList: { toggle() {} } },
  "btn-send": {},
  "btn-steer": {},
};
const helpers = [
  "escHtml", "displayThreadTitle", "statusLabel", "isThreadRunning", "isThreadWaiting", "threadIndicatorStatus", "threadStatusDot", "unescapeLinkLabel", "threadRefInfo",
  "balancedUrlPrefix", "renderInline", "parseMarkdownListLine", "isMarkdownThematicBreak", "renderMarkdownList",
  "splitTableRow", "parseTableDelimiterRow", "matchMarkdownTable", "renderMarkdown",
  "workerPlanStepIcon", "parseMarkdownDocRef", "formatDocPreviewSnippet", "docPreviewCacheKey", "classifySystemAlert",
  "formatRelativeTime", "extractDispatchedThreads", "dispatchPlanStepIcon", "coordDispatchStateIcon",
  "firstLinePreview", "extractThreadIdFromToolOutput", "summarizeToolCalls",
  "parseWorkerReport", "pendingUserRequest", "needsUserInput", "snapshotMessageState", "mergeLiveSuffix", "retainLoadedToolCalls", "reconcileMessageOrder", "mergeThreadMessages", "ensureLiveMessage", "toolCallsCount", "isIntermediateCheckin", "isHiddenApprovalWakeupMsg", "isBackgroundActivityMsg",
  "getThreadLookup", "visibleMessageContent", "isHiddenTimelineMessage", "visibleTimelineMessages", "isPublicCommentary",
  "completedChoiceAnswer", "choiceAnswerFor", "activeConversationMessages", "visibleChoiceSourceIds",
  "isSilentPolicyApproval", "messageApprovals", "messageChoices", "rememberChoice", "retainSplitAnchor", "choiceSignature", "forgetChoices", "timelineMessageContext", "groupTimelineItems", "firstUnreadMessage", "isUnreadMessage", "shouldShowReadDivider",
  "partitionWorkerThreads", "normalizeCoordRunningMode", "effectiveCoordRunningMode",
  "isCoordinatorSteerDefault", "composerRunningSendMode", "composerShortcut", "renderPressureBanner", "renderComposerQueue",
  "isAtMessageBottom",
  "readLocal", "writeLocal", "readPreference", "readDraft", "clearSubmittedDraftStorage", "releaseStoredDraft", "saveDraft", "sanitizeCachedThreadMessages", "readThreadCache", "cacheThreadMessages",
];
const code = [
  rankMatch[0],
  ...src.match(/^  const (?:findThread|isChatThread|THREAD_ID(?:_PATTERN)?|THREAD_LINK_TARGET|MARKDOWN_LABEL_CHAR|MARKDOWN_IMAGE_TARGET|DOC_PREVIEW_EXT|DOC_PREVIEW_LINE_ANCHOR|DOC_PREVIEW_MAX_CARDS|WORK_ORB_SVG|DISPATCH_TOOL_RE|workspaceBasename|handoffReportHeader) = [^\n]+;/gm),
  ...src.match(/^  const CACHE_[^\n]+;/gm),
  ...src.match(/^  const LIVE_[^\n]+;/gm),
  ...helpers.map(extractFn),
  `module.exports = { ${helpers.join(", ")}, LIVE_REPLACEMENT, LIVE_DELTA_ONLY };`
].join("\n\n");

const vm = require("vm");
const mod = { exports: {} };
const approvalsByThread = new Map([["thr_coord", new Map([
  ["req_example", { source_message_id: "approval-source" }],
])]]);
const pendingProjectCoordModes = new Map();
const previewWindow = { TerraceDOM: require("./static/dom.js") };
vm.runInNewContext(fs.readFileSync("static/code-highlight.js", "utf8"), { window: previewWindow, TextEncoder });
vm.runInNewContext(code, {
  window: previewWindow,
  module: mod, state, tr, TextEncoder, TextDecoder, liveContentSizes, localStorage, approvalsByThread, pendingProjectCoordModes,
  choicesByThread: new Map(), splitAnchors: new Map(), choiceDrafts: new Map(), inFlightChoices: new Set(),
  Date: Object.assign(function (...args) { return args.length ? new Date(...args) : new Date(browserNow); }, { now: () => ++now, parse: Date.parse }),
  $: (id) => nodes[id],
  getActiveThread: () => state.threads[0],
  focusedPane: () => null,
});
const fns = mod.exports;
for (const [gap, expected] of [[-1, true], [0, true], [32, true], [32.01, false], [140, false]]) {
  if (fns.isAtMessageBottom(gap) !== expected) throw new Error(`Unexpected sticky state at gap ${gap}`);
}

if (!fns.isThreadRunning({ status: "waiting_user", is_running: true })
    || fns.isThreadRunning({ status: "waiting_user" })) {
  throw new Error("A live worker waiting for input must still show live turn controls");
}

// 1. XSS safety in Markdown + scrollable table wrapper + safe local file ref chip
const xss = fns.renderMarkdown('<script>alert(1)</script> **bold** [bad](javascript:alert(1)) [ok](https://example.com) [Report](/tmp/report.pdf)');
if (xss.includes("<script>")) throw new Error("XSS script tag not escaped!");
if (xss.includes('href="javascript:') || /<a\b[^>]*javascript:/i.test(xss) || xss.includes('data-copy-path="javascript:')) {
  throw new Error("javascript: link not blocked!");
}
if (!xss.includes("<strong>bold</strong>")) throw new Error("Bold markdown failed!");
if (!xss.includes('href="https://example.com"')) throw new Error("Safe https link failed!");
if (!xss.includes('<span role="button" tabindex="0" class="local-file-ref" data-preview-path="/tmp/report.pdf" data-copy-path="/tmp/report.pdf"')) {
  throw new Error("Local file ref chip failed: " + xss);
}
const tbl = fns.renderMarkdown("| Agent | Work |\n| --- | --- |\n| a | done |");
if (!tbl.includes('<div class="md-table-wrap"><table>')) {
  throw new Error("Table should be wrapped in .md-table-wrap");
}

const threadId = "thr_fixture00001";
const lookup = new Map([[threadId, { id: threadId, title: '分析 <&"稿>', status: "running" }]]);
for (const target of [`thread://${threadId}`, `thread:${threadId}`, `#thread/${threadId}`]) {
  const inline = fns.renderInline(`[虚构星港成本测算分析](${target})`);
  if (!inline.includes(`href="#thread/${threadId}" class="thread-ref-link" data-jump-thread="${threadId}"`)
      || !inline.includes('class="status-dot idle"') || !inline.includes(">虚构星港成本测算分析</span>")) {
    throw new Error("Thread reference without a lookup rendered incorrectly: " + inline);
  }
}
for (const target of [
  "thread://javascript:alert(1)", 'thread://thr_bad"onclick="x', "thread://thr_space id",
  "thread://thr_space%20id", "thread://thr_x", "thread://thr_" + "x".repeat(49),
]) {
  const bad = fns.renderInline(`[x](${target})`, lookup);
  if (bad.includes("<a") || bad.includes("data-jump-thread") || bad.includes('"')) {
    throw new Error("Unsafe thread target rendered as markup: " + bad);
  }
}
const inlineCode = fns.renderMarkdown('`' + threadId + '`、`thr_unknown99`', lookup);
if (!inlineCode.includes('class="status-dot running"')
    || !inlineCode.includes('>分析 &lt;&amp;&quot;稿&gt;</span>')
    || !inlineCode.includes('title="Open 分析 &lt;&amp;&quot;稿&gt; · Working"')
    || !inlineCode.includes('<code>thr_unknown99</code>')) {
  throw new Error("Known and unknown inline-code IDs rendered incorrectly: " + inlineCode);
}
const missing = fns.renderInline('[<img src=x onerror="x">](thread://thr_unknown99)', lookup);
if (!missing.includes('class="thread-ref-link is-missing"')
    || !missing.includes('&lt;img src=x onerror=&quot;x&quot;&gt;')
    || !missing.includes('title="Thread not found in this project\n')) {
  throw new Error("Missing thread or escaped label rendered incorrectly: " + missing);
}
const nested = fns.renderInline('**[`' + threadId + '`](https://example.com)**', lookup);
if (nested.includes("thread-ref-link") || !nested.includes('><code>' + threadId + '</code></a></strong>')) {
  throw new Error("Inline-code ID inside a Markdown link created a nested anchor: " + nested);
}
const unsupported = fns.renderInline('[`' + threadId + '`](README.md)', lookup);
if (unsupported !== '[<code>' + threadId + '</code>](README.md)') {
  throw new Error("Unsupported link destination changed inline-code formatting: " + unsupported);
}
const codeSample = fns.renderInline('`[x](thread://' + threadId + ')`', lookup);
if (codeSample !== '<code>[x](thread://' + threadId + ')</code>') {
  throw new Error("Thread link syntax inside inline code was rendered as a link: " + codeSample);
}

// 2. Tool call rollup & worker dispatch detection (EN + ZH)
const sampleTools = [
  { name: "run_command", status: "done", duration_seconds: 1.2, parameters: { CommandLine: "ls" } },
  { name: "call_mcp_tool", status: "done", duration_seconds: 0.3, parameters: { ToolName: "spawn_worker_thread", Arguments: { title: "Rewrite C" } }, output: '{"thread_id": "thr_abc123"}' },
  { name: "view_file", status: "done", duration_seconds: 0.1, parameters: { Path: "a.py" } },
];
const rollup = fns.summarizeToolCalls(sampleTools);
if (fns.toolCallsCount({ tool_calls: [1, 2, 3] }) !== 3 ||
    fns.toolCallsCount({ tool_calls: [], tool_calls_count: 16 }) !== 16) {
  throw new Error("Tool counts must handle both inline calls and lightweight snapshots");
}
if (rollup.dispatchedIds.length !== 1 || rollup.dispatchedIds[0].id !== "thr_abc123") throw new Error("Worker dispatch chip missed");
if (Math.abs(rollup.totalDur - 1.6) > 1e-6) throw new Error("Unexpected totalDur: " + rollup.totalDur);

i18n.setLang("zh");
if (!fns.renderMarkdown("```js\n1+1\n```").includes(">复制</button>")) {
  throw new Error("ZH copy button label missing in renderMarkdown");
}
i18n.setLang("en");

// 3. Worker report parsing
const rep = fns.parseWorkerReport("[Worker Update — Rewrite C (`thr_abc123`)]\n- Status: **done** (0 other worker(s) still running)\n- Branch: `proj/c`\n- Summary:\nRewrote section C cleanly.");
if (rep.threadId !== "thr_abc123" || rep.status !== "done" || !rep.summary.includes("Rewrote section C")) {
  throw new Error("Bad worker report parse: " + JSON.stringify(rep));
}
const multilineRep = fns.parseWorkerReport("[Worker Update — Audit\nphase two (`thr_abc123`)]");
if (multilineRep.threadId !== "thr_abc123" || multilineRep.workerTitle !== "Audit\nphase two") {
  throw new Error("Legacy report with a multiline title lost its thread reference: " + JSON.stringify(multilineRep));
}
const linkedReport = fns.parseWorkerReport("[Worker Update] [Rewrite \\[C\\] (draft)](thread://thr_abc123)\n- Status: **blocked**\n- Summary:\nWaiting for review.");
if (linkedReport.threadId !== "thr_abc123" || linkedReport.workerTitle !== "Rewrite [C] (draft)"
    || linkedReport.status !== "blocked" || linkedReport.summary !== "Waiting for review.") {
  throw new Error("Bad linked worker report parse: " + JSON.stringify(linkedReport));
}

const naturalReport = fns.parseWorkerReport("[Worker Update] [Audit](thread://thr_abc123)\n- Status: **needs_user** (1 other worker(s) still running)\n- Branch: `shared`\n- Report:\n\n## Findings\n\nDetails:\nFull evidence.");
if (naturalReport.threadId !== "thr_abc123" || naturalReport.workerTitle !== "Audit"
    || naturalReport.status !== "needs_user" || naturalReport.summary !== "Findings") {
  throw new Error("Bad natural report parse: " + JSON.stringify(naturalReport));
}

// 4. mergeThreadMessages never clobbers richer streaming client state with empty DB snapshot
const merged = fns.mergeThreadMessages(
  [{ id: "m1", status: "streaming", content: "Streamed text so far", tool_calls: [{ id: "t1" }] }],
  [{ id: "m1", status: "streaming", content: "", tool_calls: [] }]
);
if (merged[0].content !== "Streamed text so far" || merged[0].tool_calls.length !== 1) {
  throw new Error("mergeThreadMessages clobbered live streaming state!");
}
const live = { id: "m1", status: "streaming", tool_calls: [{ id: "t1", output: "result" }] };
const settled = { id: live.id, status: "done", tool_calls: [] };
const updatedWithLiveTools = fns.retainLoadedToolCalls(live, settled);
if (updatedWithLiveTools.tool_calls !== live.tool_calls || updatedWithLiveTools.tool_calls_count !== 1) {
  throw new Error("Settlement without inline calls discarded live tools");
}
const summary = { ...settled, tool_calls_omitted: true, tool_calls_count: 1 };
const mergedWithLiveTools = fns.mergeThreadMessages([updatedWithLiveTools], [summary])[0];
if (mergedWithLiveTools.tool_calls !== live.tool_calls || mergedWithLiveTools.tool_calls_omitted) {
  throw new Error("A lightweight snapshot discarded tool calls already in memory");
}
const incomplete = { ...summary, tool_calls_count: 2 };
if (fns.retainLoadedToolCalls(live, incomplete) !== incomplete) {
  throw new Error("A partial live array was treated as the complete history");
}
const runningTools = { ...live, tool_calls: [{ status: "running" }] };
if (fns.retainLoadedToolCalls(runningTools, summary) !== summary) {
  throw new Error("A still-running tool was treated as settled history");
}
const terminal = { id: "m1", status: "interrupted", content: "Completed over WebSocket" };
const newer = { id: "m2", status: "done", content: "Next prompt" };
const inFlight = fns.mergeThreadMessages([terminal, newer], [{ id: "m1", status: "streaming" }], new Map());
if (inFlight[0] !== terminal || inFlight[1] !== newer) {
  throw new Error("Older GET response replaced in-flight WebSocket events");
}
const streaming = { id: "m3", status: "streaming", content: "An earlier longer draft", tool_calls: [{ status: "running" }] };
const baseline = fns.snapshotMessageState([streaming]);
const incoming = { ...streaming };
streaming.content = "Shorter";
streaming[fns.LIVE_REPLACEMENT] = Symbol();
streaming.tool_calls = [{ status: "done", output: "ok" }];
const updated = fns.mergeThreadMessages([streaming], [incoming], baseline)[0];
if (updated.content !== "Shorter" || updated.tool_calls[0].status !== "done") {
  throw new Error("GET response reverted a live replacement or tool completion");
}
const delta = { id: "m3", status: "streaming", content: "A long suffix", tool_calls: [], [fns.LIVE_DELTA_ONLY]: true };
const db = { id: "m3", status: "streaming", content: "Prefix", tool_calls: [] };
if (fns.mergeThreadMessages([delta], [db], new Map())[0].content !== "Prefix") {
  throw new Error("A delta without its prefix replaced the database text");
}
const suffix = { ...delta, content: "漢🙂!" };
liveContentSizes.set(suffix, Buffer.byteLength("Prefix漢🙂!"));
const overlappingSnapshot = { ...db, content: "Prefix漢" };
if (fns.mergeThreadMessages([suffix], [overlappingSnapshot], new Map())[0].content !== "Prefix漢🙂!") {
  throw new Error("An overlapping snapshot dropped or duplicated a live UTF-8 suffix");
}
// A stale snapshot after a split must not reorder a delta-only live row by the browser clock.
{
  const row = (id, sec, extra = {}) => ({ id, role: "user", status: "done", content: id, created_at: `2026-01-02T03:04:0${sec}.000000Z`, ...extra });
  const original = row("live", 5, { role: "assistant", status: "streaming" });
  const cache = [row("first", 4), row("before", 5, { role: "assistant" }), row("input", 7),
    row("live", 8, { role: "assistant" }), row("queued", 9)];
  for (const browser of ["2026-01-02T03:03:10.000Z", "2026-01-02T03:04:07.500Z", "2026-01-02T03:06:10.000Z"]) {
    browserNow = browser;
    state.messagesByThread = {};
    const next = fns.ensureLiveMessage("thread", "next");
    next.content = "Reply";
    const order = fns.mergeThreadMessages([...cache, next], [cache[0], original], fns.snapshotMessageState([cache[0], original]), { preserveOlderPrefix: true }).map((m) => m.id).join();
    if (order !== "first,before,input,live,queued,next") throw new Error(`Browser clock ${browser} reordered a live row: ${order}`);
  }
}
// Server-side promotion into work_trace or removal from work_trace must not be resurrected by stale cache.
const stalePreTool = { id: "m4", status: "streaming", content: "Checking files...", tool_calls: [], work_trace: [] };
const promotedSnap = { id: "m4", status: "streaming", content: "", tool_calls: [], work_trace: [{ id: "c1", kind: "commentary", text: "Checking files..." }] };
const mergedPromoted = fns.mergeThreadMessages([stalePreTool], [promotedSnap], fns.snapshotMessageState([stalePreTool]))[0];
if (mergedPromoted.content !== "" || mergedPromoted.work_trace.length !== 1) {
  throw new Error("Stale pre-tool cache resurrected promoted content: " + JSON.stringify(mergedPromoted));
}
const staleTrace = { id: "m5", status: "streaming", content: "", tool_calls: [], work_trace: [{ id: "c1", kind: "commentary", text: "One" }, { id: "c2", kind: "commentary", text: "Two" }] };
const trimmedSnap = { id: "m5", status: "streaming", content: "Two", tool_calls: [], work_trace: [{ id: "c1", kind: "commentary", text: "One" }] };
const mergedTrimmed = fns.mergeThreadMessages([staleTrace], [trimmedSnap], fns.snapshotMessageState([staleTrace]))[0];
if (mergedTrimmed.content !== "Two" || mergedTrimmed.work_trace.length !== 1) {
  throw new Error("Stale trace cache resurrected removed trace item: " + JSON.stringify(mergedTrimmed));
}
const historicalCheckin = { threadRole: "coordinator", prevRole: "worker_report", isLast: false };
const toolOnly = { id: "tool-only", thread_id: "thr_coord", role: "assistant", status: "done", content: " \n", tool_calls_count: 1 };
for (const [reason, message] of [
  ["reply", { ...toolOnly, content: "The release is ready." }],
  ["attachment", { ...toolOnly, attachments: [{ id: "att_example" }] }],
  ["approval", { ...toolOnly, id: "approval-source" }],
  ["partial interrupted reply", { ...toolOnly, status: "interrupted", content: "An update." }],
  ["streaming", { ...toolOnly, status: "streaming" }],
  ["blank turn without tools", { ...toolOnly, tool_calls_count: 0 }],
]) {
  if (fns.isBackgroundActivityMsg(message, historicalCheckin)) {
    throw new Error(reason + " must stay visible in the timeline");
  }
}
if (!fns.isBackgroundActivityMsg(toolOnly, historicalCheckin)
    || fns.isBackgroundActivityMsg(toolOnly, { ...historicalCheckin, isLast: true })
    || fns.isBackgroundActivityMsg(toolOnly, { ...historicalCheckin, prevRole: "user" })
    || fns.isBackgroundActivityMsg(toolOnly, { ...historicalCheckin, threadRole: "worker" })) {
  throw new Error("Only historical, tool-only Coordinator turns after a worker report should fold");
}

// 5. Consecutive worker reports + intermediate Coordinator check-ins fold into ONE background group
const grouped = fns.groupTimelineItems([
  { id: "1", role: "user", content: "Start rewrite", status: "done" },
  { id: "2", role: "assistant", content: "Spawning workers", status: "done" },
  { id: "3", role: "worker_report", content: "Report 1", status: "done" },
  { ...toolOnly, id: "4" },
  { id: "5", role: "worker_report", content: "Report 2", status: "done" },
  { ...toolOnly, id: "6" },
  { id: "7", role: "worker_report", content: "Report 3", status: "done" },
  { id: "8", role: "assistant", content: "Final synthesis!", status: "done" },
], "coordinator");
if (grouped.length !== 4 || grouped[2].kind !== "bg_group" || grouped[2].items.length !== 5 || grouped[3].item.m.id !== "8") {
  throw new Error("Expected 5 consecutive background items grouped into 1 bg_group: " + JSON.stringify(grouped.map(g => g.kind)));
}

const split = fns.groupTimelineItems(grouped[2].items.map(({m}) => m), "coordinator", "5");
if (split.map(({kind}) => kind).join(",") !== "bg_group,unread_divider,bg_group"
    || split[0].items[split[0].items.length - 1].m.id !== "4" || split[2].items[0].m.id !== "5") {
  throw new Error("Background activity crossed the unread boundary");
}

const visibleReplies = fns.groupTimelineItems([
  grouped[2].items[0].m,
  { id: "reply", role: "assistant", content: "User-facing Coordinator reply", status: "done" },
  grouped[2].items[2].m,
  grouped[2].items[4].m,
  { id: "next", role: "user", content: "Continue", status: "done" },
], "coordinator");
if (visibleReplies.map(({kind}) => kind).join(",") !== "msg,msg,bg_group,msg"
    || visibleReplies[1].item.m.id !== "reply"
    || visibleReplies[2].items.map(({m}) => m.id).join(",") !== "5,7") {
  throw new Error("Visible Coordinator replies must split runs of worker reports");
}

const transcript = [
  { id: "u", role: "user", status: "done" },
  { id: "r1", role: "assistant", status: "done" },
  { id: "r2", role: "system", status: "error" },
  { id: "r3", role: "assistant", status: "streaming" },
];
for (const [marker, count, expected] of [
  ["", 0, undefined], ["", 1, "r2"], ["", 2, "r1"], ["", 3, "u"],
  ["u", 2, "r1"], ["r3", 0, undefined], ["missing", 3, "u"],
]) {
  if (fns.firstUnreadMessage({last_read_message_id: marker, unread_count: count}, transcript)?.id !== expected) {
    throw new Error("Wrong unread boundary for " + marker + " and count " + count);
  }
}

if (fns.firstUnreadMessage({last_read_message_id: "", unread_count: 2, read_watermark_set: 1},
                           transcript)?.id !== "u") {
  throw new Error("A force reset must reopen before the first message, including a user message");
}

// 5b. System approval decision wake-up bubbles stay hidden and do not count toward unread divider threshold
const approvalApproved = {
  id: "appr_1", role: "user", content: "Approval approved.", status: "done",
  hidden_context: "Approval req_1 was approved by the authenticated user. Granted scope: once.",
};
const approvalDenied = {
  id: "appr_2", role: "user", content: "Approval denied.", status: "done",
  hidden_context: "Approval req_2 was denied by the authenticated user. Granted scope: once.",
};
const approvalCached = {
  id: "appr_3", role: "user", content: "Approval approved.", status: "done",
  has_hidden_context: true,
};
const legacyApproved = { ...approvalApproved, hidden_context: "The authenticated owner approved the federated draft. Terrace handles dispatch automatically only on approval. Do not resend it." };
const legacyDenied = { ...approvalDenied, hidden_context: "The authenticated owner denied the federated draft." };
const manualApproved = { id: "manual_1", role: "user", content: "Approval approved.", status: "done" };
const manualDenied = { id: "manual_2", role: "user", content: "Approval denied.", status: "done", has_hidden_context: false };
const withAttachment = { ...approvalApproved, id: "appr_att", attachments: [{ id: "att_1" }] };
const coordForwarded = { id: "coord_1", role: "coordinator", content: "Approval approved.", status: "done", hidden_context: "Approval req_1" };
for (const hiddenMsg of [approvalApproved, approvalDenied, approvalCached, legacyApproved, legacyDenied]) {
  if (!fns.isHiddenApprovalWakeupMsg(hiddenMsg)) {
    throw new Error("System approval wake-up must be hidden: " + hiddenMsg.id);
  }
}
for (const shownMsg of [manualApproved, manualDenied, withAttachment, coordForwarded,
  { ...manualApproved, hidden_context: "" }, { ...legacyDenied, choice_request_id: "choice" },
  { ...approvalCached, hidden_context: "Unrelated context" }]) {
  if (fns.isHiddenApprovalWakeupMsg(shownMsg)) {
    throw new Error("Non-approval or genuine user message must remain visible: " + shownMsg.id);
  }
}
const timelineWithApprovals = [
  { id: "a1", role: "assistant", content: "Requesting approval.", status: "done" },
  approvalApproved,
  { id: "a2", role: "assistant", content: "Resumed after approval.", status: "done" },
  manualApproved,
  approvalDenied,
  { id: "a3", role: "assistant", content: "Skipped after denial.", status: "done" },
];
const groupedApprovals = fns.groupTimelineItems(timelineWithApprovals, "worker", "appr_1");
if (groupedApprovals.map((e) => e.kind === "unread_divider" ? "DIV" : e.item.m.id).join(",") !== "a1,DIV,a2,manual_1,a3") {
  throw new Error("Unexpected timeline with approval wake-ups: " + JSON.stringify(groupedApprovals));
}
const danglingDivider = fns.groupTimelineItems([timelineWithApprovals[0], approvalApproved], "worker", "appr_1");
if (danglingDivider.some((e) => e.kind === "unread_divider")) {
  throw new Error("Hidden approval wake-up at tail must not leave a dangling unread divider");
}
// 2 visible messages + 1 hidden approval wake-up must NOT reach the >= 3 auto divider threshold.
if (fns.shouldShowReadDivider({ messageId: "a1", manual: false }, [
  timelineWithApprovals[0], approvalApproved, timelineWithApprovals[2],
], "worker")) {
  throw new Error("Hidden approval wake-up must not count toward the >= 3 unread divider threshold");
}
// 2 visible messages + 1 genuine user-typed "Approval approved." DOES reach >= 3.
if (!fns.shouldShowReadDivider({ messageId: "a1", manual: false }, [
  timelineWithApprovals[0], manualApproved, timelineWithApprovals[2],
], "worker")) {
  throw new Error("Genuine user message must count toward the >= 3 unread divider threshold");
}
// Cached approval wake-up retains has_hidden_context even after stripping hidden_context.
fns.cacheThreadMessages("approval_cache", [approvalApproved, manualApproved]);
const cachedApprovalMsgs = fns.readThreadCache("approval_cache").messages;
if (!fns.isHiddenApprovalWakeupMsg(cachedApprovalMsgs[0]) || fns.isHiddenApprovalWakeupMsg(cachedApprovalMsgs[1])) {
  throw new Error("Cached approval wake-up flag broke: " + JSON.stringify(cachedApprovalMsgs));
}
fns.cacheThreadMessages("approval_cache_2", cachedApprovalMsgs);
if (!fns.isHiddenApprovalWakeupMsg(fns.readThreadCache("approval_cache_2").messages[0])) {
  throw new Error("Re-caching stripped has_hidden_context");
}

// 6. partitionWorkerThreads sorts active threads by urgency and splits resolved into collapsed list
const part = fns.partitionWorkerThreads([
  { id: "c", role: "coordinator", status: "idle", updated_at: "2026-11-20T10:00:00Z" },
  { id: "w_idle", role: "worker", status: "idle", updated_at: "2026-11-20T10:05:00Z" },
  { id: "w_res1", role: "worker", status: "resolved", updated_at: "2026-11-20T10:01:00Z" },
  { id: "w_done", role: "worker", status: "done", updated_at: "2026-11-20T10:02:00Z" },
  { id: "w_wait", role: "worker", status: "waiting_user", updated_at: "2026-11-20T10:00:00Z" },
  { id: "w_run", role: "worker", status: "running", updated_at: "2026-11-20T10:03:00Z" },
  { id: "w_err", role: "worker", status: "error", updated_at: "2026-11-20T10:04:00Z" },
  { id: "w_res2", role: "worker", status: "resolved", updated_at: "2026-11-20T10:06:00Z" },
]);
const activeIds = part.active.map((t) => t.id).join(",");
const resolvedIds = part.resolved.map((t) => t.id).join(",");
if (activeIds !== "w_wait,w_run,w_err,w_done,w_idle") {
  throw new Error("Unexpected active thread order: " + activeIds);
}
if (resolvedIds !== "w_res2,w_res1") {
  throw new Error("Unexpected resolved thread order: " + resolvedIds);
}

// 7. Queue controls and shortcut modes.
const shortcut = fns.composerShortcut;
if (shortcut({ key: "Enter" }, true) !== "queue" ||
    shortcut({ key: "Enter" }, true, "queue") !== "queue" ||
    shortcut({ key: "Enter" }, true, "steer") !== "steer" ||
    shortcut({ key: "Enter", metaKey: true }, true, "steer") !== "steer" ||
    shortcut({ key: "Enter", ctrlKey: true }, true, "steer") !== "steer" ||
    shortcut({ key: "Enter", shiftKey: true }, true, "steer") !== null ||
    shortcut({ key: "Enter", isComposing: true }, true, "steer") !== null ||
    shortcut({ key: "ArrowUp" }, true, "steer") !== "recall" ||
    shortcut({ key: "Enter", metaKey: true }, true) !== "steer" ||
    shortcut({ key: "Enter", ctrlKey: true }, false) !== "auto" ||
    shortcut({ key: "Enter", ctrlKey: true }, false, "steer") !== "auto" ||
    shortcut({ key: "Enter", shiftKey: true }, true) !== null ||
    shortcut({ key: "Enter", isComposing: true }, true) !== null ||
    shortcut({ key: "ArrowUp", ctrlKey: true }, true) !== null ||
    shortcut({ key: "ArrowUp" }, true) !== "recall") {
  throw new Error("Unexpected composer shortcut behavior");
}
const coordThread = { id: "thr_c", role: "coordinator", status: "running" };
const coordPendingThread = { id: "thr_cp", role: "coordinator", status: "running", pending_request: { id: "req_1" } };
const workerThread = { id: "thr_w", role: "worker", status: "running" };
const steerProj = { id: "proj_steer", coordinator_running_mode: "steer" };
const choice = { thread_id: coordThread.id, source_message_id: "ask", id: "req_choice", choice: {}, owner: "user", status: "pending" };
const withChoice = { ...coordThread, pending_request: choice };
if (!fns.needsUserInput(withChoice) || fns.composerRunningSendMode(withChoice, steerProj) !== "steer") {
  throw new Error("Choice cards must allow corrections while awaiting a reply");
}
fns.rememberChoice(choice);
const before = fns.choiceSignature(coordThread.id);
fns.rememberChoice({ ...choice, status: "completed" });
fns.rememberChoice(choice);
if (before === fns.choiceSignature(coordThread.id) ||
    fns.messageChoices({ id: "ask", thread_id: coordThread.id })[0]?.status !== "completed") {
  throw new Error("Stale hydration reopened a completed choice");
}
fns.forgetChoices(coordThread.id);
if (fns.choiceSignature(coordThread.id)) throw new Error("Forgotten thread retained choice state");
const defaultProj = { id: "proj_default" };
const queueProj = { id: "proj_queue", coordinator_running_mode: "queue" };
if (fns.isCoordinatorSteerDefault(coordThread, steerProj) !== true ||
    fns.isCoordinatorSteerDefault(coordThread, defaultProj) !== true ||
    fns.isCoordinatorSteerDefault(coordThread, queueProj) !== false ||
    fns.isCoordinatorSteerDefault(workerThread, steerProj) !== false ||
    fns.composerRunningSendMode(coordThread, steerProj) !== "steer" ||
    fns.composerRunningSendMode(coordThread, defaultProj) !== "steer" ||
    fns.composerRunningSendMode(coordThread, queueProj) !== "queue" ||
    fns.composerRunningSendMode(coordPendingThread, steerProj) !== "queue" ||
    fns.composerRunningSendMode(workerThread, steerProj) !== "steer" ||
    fns.composerRunningSendMode(workerThread, queueProj) !== "steer" ||
    fns.composerRunningSendMode({ ...workerThread, pending_request: choice }, queueProj) !== "steer" ||
    fns.composerRunningSendMode({ ...workerThread, pending_request: { approval: {} } }, steerProj) !== "queue" ||
    fns.composerRunningSendMode({ role: "chat" }, steerProj) !== "queue") {
  throw new Error("Unexpected running thread send mode");
}
pendingProjectCoordModes.set("proj_steer", { mode: "queue", dirty: false });
if (fns.isCoordinatorSteerDefault(coordThread, steerProj) !== false ||
    fns.composerRunningSendMode(coordThread, steerProj) !== "queue") {
  throw new Error("Optimistic pending coordinator_running_mode override ignored");
}
pendingProjectCoordModes.delete("proj_steer");
for (const thread of [coordThread, workerThread]) {
  const live = { id: "sleep", status: "streaming", wait_started_ms: 1000, tool_calls: [] };
  state.messagesByThread[thread.id] = [live];
  if (fns.threadIndicatorStatus(thread) !== "waiting" || fns.composerRunningSendMode(thread, queueProj) !== "steer") {
    throw new Error("A reply should wake the sleeping turn");
  }
  const snapshot = { ...live };
  const prior = fns.snapshotMessageState([live]);
  live.wait_started_ms = 0;
  live.waited_ms = 2000;
  const merged = fns.mergeThreadMessages([live], [snapshot], prior)[0];
  const usualMode = thread.role === "worker" ? "steer" : "queue";
  if (merged.wait_started_ms || merged.waited_ms !== 2000 || fns.composerRunningSendMode(thread, queueProj) !== usualMode) {
    throw new Error("A stale snapshot restored a completed sleep or changed the usual send mode");
  }
  delete state.messagesByThread[thread.id];
}
fns.rememberChoice({...choice, thread_id: "thr_abc123", status: "completed", question: "Format?",
  resolution_summary: "Table", choice: {answer: {selected_ids: ["table"]}}});
state.queueByThread.thr_abc123 = [{id: "queued", choice_request_id: choice.id, is_request_reply: true, content: "Table"}];
state.messagesByThread.thr_abc123 = [{id: "ask", role: "assistant"}];
const queuePane = {activeThreadId: "thr_abc123", el: (id) => nodes[id]};
fns.renderComposerQueue(queuePane);
const preview = nodes["composer-queue"].innerHTML;
if (!preview.includes("Queued (1)") || !preview.includes("Format?") || preview.includes("Table") ||
    preview.includes("queue-actions")) throw new Error("Expected a read-only choice preview without a duplicate answer");
state.messagesByThread.thr_abc123 = [];
fns.renderComposerQueue(queuePane);
if (!nodes["composer-queue"].innerHTML.includes("Table")) throw new Error("Missing offscreen queued answer");
fns.forgetChoices("thr_abc123");
state.queueByThread.thr_abc123 = [{ id: 'queue"id', content: "<img onerror=alert(1)>", attachments: [{}], reply_to: { message_id: "msg_orig", block_index: 1, excerpt: "<b>quoted</b> snippet" } }];
fns.renderComposerQueue({ el: (id) => nodes[id] });
const tray = nodes["composer-queue"];
if (!tray.innerHTML.includes("Queued (1)") || !tray.innerHTML.includes('id="btn-queue-run-next"') ||
    !tray.innerHTML.includes('data-queue-edit="queue&quot;id"') || !tray.innerHTML.includes("1 attachment") ||
    !tray.innerHTML.includes("queue-reply-hint") || !tray.innerHTML.includes("&lt;b&gt;quoted&lt;/b&gt; snippet") ||
    tray.innerHTML.includes("<img") || tray.innerHTML.includes("<b>")) throw new Error("Queue actions, count, reply hint, or escaping broke");
state.threads[0].status = "running";
i18n.setLang("zh");
fns.renderComposerQueue({ el: (id) => nodes[id] });
if (!tray.innerHTML.includes("已排队 (1)") || tray.innerHTML.includes("btn-queue-run-next")) {
  throw new Error("Running queue must hide Run next and honor the current language");
}
// While a worker has an open needs_user request, hide Steer and show a blocked hint.
state.threads[0].role = "worker";
state.threads[0].status = "waiting_user";
state.threads[0].pending_request = { id: "req_open", owner: "user", kind: "authorization", status: "pending" };
fns.renderComposerQueue({ el: (id) => nodes[id] });
if (!tray.innerHTML.includes("queue-blocked-hint") || !tray.innerHTML.includes("等待处理上方请求") ||
    tray.innerHTML.includes("data-queue-steer")) {
  throw new Error("Queue under needs_user must hide Steer and display blocked hint");
}
i18n.setLang("en");
fns.renderComposerQueue({ el: (id) => nodes[id] });
if (!tray.innerHTML.includes("Paused — answer or dismiss above") || tray.innerHTML.includes("data-queue-steer")) {
  throw new Error("EN queue under needs_user must hide Steer and display blocked hint");
}
state.threads[0].pending_request = null;
state.threads[0].status = "running";

// 8. Draft isolation, legacy preferences, and bounded UTF-8 transcript caching.
storage.set("agy_projects_drawer_tab", "changes");
if (fns.readPreference("drawer_tab") !== "changes") throw new Error("Legacy preference ignored");
storage.set("terrace_drawer_tab", "library");
if (fns.readPreference("drawer_tab") !== "library") throw new Error("Current preference ignored");
fns.saveDraft("a", "  first\n");
fns.saveDraft("b", "second");
delete state.draftsByThread.a;
if (fns.readDraft("a") !== "  first\n" || fns.readDraft("b") !== "second") throw new Error("Drafts mixed or changed");
fns.saveDraft("a", "");
if (storage.has("terrace_draft_a")) throw new Error("Empty draft persisted");
const original = "字".repeat(2000);
const messages = Array.from({ length: 43 }, (_, i) => ({ id: String(i), tool_calls: [{ output: original }] }));
fns.cacheThreadMessages("a", messages);
const saved = fns.readThreadCache("a").messages;
const tool = saved.at(-1).tool_calls[0];
if (saved.length !== 40 || saved[0].id !== "3" || !tool.output_truncated ||
    Buffer.byteLength(tool.output) > 4096 || messages.at(-1).tool_calls[0].output !== original) {
  throw new Error("Message or tool output cache bounds failed");
}
fns.cacheThreadMessages("oversized", []);
fns.cacheThreadMessages("oversized", [{ id: "big", content: "字".repeat(90000) }]);
if (storage.has("terrace_cache_oversized")) throw new Error("Oversized cache persisted");
for (let i = 0; i < 20; i++) fns.cacheThreadMessages(`t${i}`, []);
if (fns.readThreadCache("a") || !fns.readThreadCache("t0") ||
    Array.from(storage.keys()).filter((key) => key.startsWith("terrace_cache_")).length !== 20) {
  throw new Error("Oldest cache was not pruned");
}
storage.set("terrace_cache_t19", "invalid");
if (fns.readThreadCache("t19") !== null) throw new Error("Invalid cache accepted");
storage.set("terrace_cache_t19", '{"messages":[null]}');
if (fns.readThreadCache("t19") !== null) throw new Error("Malformed cached message accepted");
localStorage.setItem = () => { throw new Error("Quota exceeded"); };
fns.saveDraft("quota", "still available");
fns.cacheThreadMessages("quota", []);
if (fns.readDraft("quota") !== "still available") throw new Error("Quota error lost in-session draft");

// 9. Inline Markdown document preview card parsing, deduping, snippet formatting & alert classification.
const mdFile = fns.parseMarkdownDocRef("file:///tmp/work/summary.md#L10-L20", "summary.md");
const mdPlain = fns.parseMarkdownDocRef("/tmp/work/summary.md", "Summary");
const mdRel = fns.parseMarkdownDocRef("./docs/report.markdown", "report");
const mdHashName = fns.parseMarkdownDocRef("/tmp/work/notes#1.md", "notes#1.md");
const mdEncodedExt = fns.parseMarkdownDocRef("file:///tmp/work/report%2Emd#L10", "report.md");
const mdDraftHash = fns.parseMarkdownDocRef("./plan.md#draft.md", "plan.md#draft.md");
for (const anchor of ["l5-l2", "L116-128", "116", "116-128", "L0"]) {
  if (fns.parseMarkdownDocRef("./plan.md#" + anchor)?.fetchPath !== "./plan.md") {
    throw new Error("Markdown preview did not strip line anchor " + anchor);
  }
}
const mdRelSlash = fns.parseMarkdownDocRef(".//tmp/work/summary.md", "summary.md");
if (!mdFile || mdFile.filename !== "summary.md" || mdFile.fetchPath !== "file:///tmp/work/summary.md"
    || mdFile.rawPath !== "file:///tmp/work/summary.md#L10-L20") {
  throw new Error("Bad markdown doc ref parse: " + JSON.stringify(mdFile));
}
if (!mdPlain || mdPlain.dedupKey !== mdFile.dedupKey) {
  throw new Error("Equivalent file:// and /abs paths must share dedupKey");
}
if (!mdRel || mdRel.filename !== "report.markdown" || !mdHashName || mdHashName.filename !== "notes#1.md") {
  throw new Error("Relative .markdown or literal # filename failed");
}
if (!mdEncodedExt || mdEncodedExt.filename !== "report.md" || mdEncodedExt.fetchPath !== "file:///tmp/work/report%2Emd") {
  throw new Error("Percent-encoded .md with line anchor failed: " + JSON.stringify(mdEncodedExt));
}
if (!mdDraftHash || mdDraftHash.fetchPath !== "./plan.md#draft.md" || mdDraftHash.filename !== "plan.md#draft.md") {
  throw new Error("Literal # filename must keep exact fetchPath: " + JSON.stringify(mdDraftHash));
}
if (!mdRelSlash || mdRelSlash.dedupKey === mdPlain.dedupKey) {
  throw new Error("Relative .//tmp path must not collide with absolute /tmp path");
}
for (const rejected of [
  "file:///tmp/main.go", "/tmp/script.py", "/tmp/projects.db.bak",
  "/tmp/config.json", "/tmp/notes.txt", "https://example.com/readme.md",
]) {
  if (fns.parseMarkdownDocRef(rejected)) {
    throw new Error("Non-local or non-markdown file should be rejected: " + rejected);
  }
}
const snippet = fns.formatDocPreviewSnippet(
  "---\ntitle: Test\n---\n\n# Quarterly Audit\n\n- **Latency** dropped by 32%\n- See [details](./more.md)\n```\ncode\n```\n| Col | Val |\n| --- | --- |\n| A | 1 |\nFinal note."
);
if (snippet.empty || snippet.heading !== "Quarterly Audit"
    || !snippet.excerpt.includes("Latency dropped by 32%")
    || !snippet.excerpt.includes("See details")
    || snippet.excerpt.includes("```")) {
  throw new Error("Unexpected doc preview snippet: " + JSON.stringify(snippet));
}
if (!fns.formatDocPreviewSnippet("   \n\n").empty) {
  throw new Error("Blank markdown should report empty");
}

const authErr = fns.classifySystemAlert({
  role: "assistant", status: "error", content: "**Error:** Authentication failed. Please sign in again.",
});
if (!authErr || authErr.kind !== "auth" || authErr.tone !== "danger" || authErr.leadMarkdown !== "") {
  throw new Error("Auth error alert classification failed: " + JSON.stringify(authErr));
}
const partialQuota = fns.classifySystemAlert({
  role: "assistant", status: "error",
  content: "Checked workspace first.\n\n**Error:** Your account is in arrears (insufficient_quota).",
});
if (!partialQuota || partialQuota.kind !== "quota" || partialQuota.tone !== "warning"
    || partialQuota.leadMarkdown !== "Checked workspace first.") {
  throw new Error("Partial reply + quota error failed: " + JSON.stringify(partialQuota));
}
const directLogin = fns.classifySystemAlert({
  role: "assistant", status: "done", content: "You are not logged in. Please sign in again.",
});
const directApiKey = fns.classifySystemAlert({
  role: "assistant", status: "done", content: "Error: Invalid API key provided.",
});
const directAuthPrefix = fns.classifySystemAlert({
  role: "assistant", status: "done", content: "Authentication error: Invalid signature.",
});
const directRate = fns.classifySystemAlert({
  role: "assistant", status: "done", content: "Rate limit exceeded (429 Too Many Requests). Try again shortly.",
});
const tokenRateLimit = fns.classifySystemAlert({
  role: "assistant", status: "error", content: "**Error:** HTTP 429: token rate limit exceeded",
});
const genericDriver = fns.classifySystemAlert({
  role: "assistant", status: "error", content: "**Error:** Driver process exited with code 2.",
});
const quotedErrInErrorTurn = fns.classifySystemAlert({
  role: "assistant", status: "error",
  content: "Quoted log:\n\n**Error:** earlier note\n\n**Error:** Authentication failed.",
});
if (directLogin?.kind !== "auth" || directApiKey?.kind !== "auth" || directAuthPrefix?.kind !== "auth"
    || directRate?.kind !== "rate_limit" || tokenRateLimit?.kind !== "rate_limit"
    || genericDriver?.kind !== "driver"
    || quotedErrInErrorTurn?.kind !== "auth"
    || !quotedErrInErrorTurn.leadMarkdown.includes("**Error:** earlier note")) {
  throw new Error("Direct/driver alert classification failed");
}
for (const benign of [
  { role: "user", status: "done", content: "Authentication failed. Sign in again." },
  { role: "assistant", status: "streaming", content: "Authentication failed. Sign in again." },
  { role: "assistant", status: "done", content: "An API key is a secret credential used for REST calls." },
  { role: "assistant", status: "done", content: "Set the API key before running the example." },
  { role: "assistant", status: "done", content: "Updated 429 tests." },
  { role: "assistant", status: "done", content: "See [audit.md](file:///tmp/audit.md) for the unauthorized access fix." },
  { role: "assistant", status: "done", content: "# Auth Guide\n\nWhen `Authentication failed` happens, refresh tokens." },
  { role: "assistant", status: "done", content: "We added rate limiting middleware to protect the endpoint." },
  { role: "assistant", status: "done", content: "Explaining error format:\n\n**Error:** sample text in prose." },
]) {
  if (fns.classifySystemAlert(benign) !== null) {
    throw new Error("False positive system alert for benign message: " + JSON.stringify(benign));
  }
}
for (const status of ["done", "in_progress", "pending", "blocked", "skipped"]) {
  const icon = fns.workerPlanStepIcon(status);
  if (!icon.includes("<svg ") || !icon.includes("worker-plan-step-icon")) {
    throw new Error("Missing SVG step icon for status: " + status);
  }
  const popIcon = fns.dispatchPlanStepIcon(status);
  if (!popIcon.includes("<svg ") || !popIcon.includes("dispatch-step-ico")) {
    throw new Error("Missing dispatch popover SVG step icon for status: " + status);
  }
}
for (const status of ["done", "resolved", "waiting_user", "error"]) {
  const stateIcon = fns.coordDispatchStateIcon(status);
  if (!stateIcon.includes("<svg ") || !stateIcon.includes("coord-dispatch-state-svg")) {
    throw new Error("Missing dispatch state SVG icon for status: " + status);
  }
}

// 10. Relative time formatter (EN + ZH) and Coordinator dispatch thread extraction / deduplication
const baseNow = Date.parse("2026-11-24T12:00:00Z");
i18n.setLang("en");
if (fns.formatRelativeTime("2026-11-24T11:59:30Z", baseNow) !== "Just now"
    || fns.formatRelativeTime("2026-11-24T11:57:00Z", baseNow) !== "3m ago"
    || fns.formatRelativeTime("2026-11-24T10:00:00Z", baseNow) !== "2h ago"
    || fns.formatRelativeTime("2026-11-20T12:00:00Z", baseNow) !== "4d ago"
    || fns.formatRelativeTime("", baseNow) !== ""
    || fns.formatRelativeTime("not-a-date", baseNow) !== "") {
  throw new Error("EN formatRelativeTime failed");
}
i18n.setLang("zh");
if (fns.formatRelativeTime("2026-11-24T11:59:30Z", baseNow) !== "刚刚"
    || fns.formatRelativeTime("2026-11-24T11:57:00Z", baseNow) !== "3 分钟前"
    || fns.formatRelativeTime("2026-11-24T10:00:00Z", baseNow) !== "2 小时前"
    || fns.formatRelativeTime("2026-11-20T12:00:00Z", baseNow) !== "4 天前") {
  throw new Error("ZH formatRelativeTime failed");
}
i18n.setLang("en");

const dispatchLookup = new Map([
  ["thr_coord001", { id: "thr_coord001", role: "coordinator", title: "Coordinator", status: "idle" }],
  ["thr_work001", { id: "thr_work001", role: "worker", title: "Failure predictor", status: "running" }],
  ["thr_work002", { id: "thr_work002", role: "worker", title: "Telemetry audit", status: "done" }],
  ["thr_work003", { id: "thr_work003", role: "worker", title: "Mentioned only", status: "done" }],
]);
const extracted = fns.extractDispatchedThreads({
  role: "assistant",
  tool_calls: [
    {
      name: "call_mcp_tool",
      parameters: { ToolName: "spawn_worker_thread", Arguments: { title: "Failure predictor" } },
      output: JSON.stringify({ thread_id: "thr_work001" }),
      status: "done",
    },
    {
      name: "call_mcp_tool",
      parameters: { ToolName: "message_worker_thread", Arguments: { thread_id: "thr_work002", message: "Follow up" } },
      output: JSON.stringify({ ok: true }),
      status: "done",
    },
    {
      name: "call_mcp_tool",
      parameters: { ToolName: "resolve_worker_thread", Arguments: { thread_id: "thr_work003" } },
      output: JSON.stringify({ ok: true, thread_id: "thr_work003", status: "resolved" }),
      status: "done",
    },
  ],
  content: (
    "Started [Failure predictor](thread://thr_work001), messaged [Telemetry audit](thread://thr_work002), "
    + "and resolved [Mentioned only](thread://thr_work003).\n"
    + "Ignore self [Coordinator](thread://thr_coord001), unknown [Ghost](thread://thr_ghost99)."
  ),
}, dispatchLookup, "thr_coord001");
if (extracted.map((x) => x.id).join(",") !== "thr_work001,thr_work002"
    || extracted[0].title !== "Failure predictor"
    || extracted[1].title !== "Telemetry audit") {
  throw new Error("Unexpected extractDispatchedThreads result: " + JSON.stringify(extracted));
}
const mentionOnly = fns.extractDispatchedThreads({
  role: "assistant",
  tool_calls: [],
  content: "Reviewed [Failure predictor](thread://thr_work001) and [Mentioned only](thread://thr_work003).",
}, dispatchLookup, "thr_coord001");
if (mentionOnly.length !== 0) {
  throw new Error("Prose-only thread mentions must not render dispatch rows: " + JSON.stringify(mentionOnly));
}
const resolveOnly = fns.extractDispatchedThreads({
  role: "assistant",
  tool_calls: [{
    name: "call_mcp_tool",
    parameters: { ToolName: "resolve_worker_thread", Arguments: { thread_id: "thr_work002" } },
    output: JSON.stringify({ ok: true, thread_id: "thr_work002", status: "resolved" }),
    status: "done",
  }],
  content: "[Telemetry audit](thread://thr_work002) resolved.",
}, dispatchLookup, "thr_coord001");
if (resolveOnly.length !== 0) {
  throw new Error("resolve_worker_thread must not render dispatch rows: " + JSON.stringify(resolveOnly));
}
const omittedHistory = fns.extractDispatchedThreads({
  role: "assistant",
  tool_calls: [],
  tool_calls_count: 1,
  tool_calls_omitted: true,
  content: "[Failure predictor](thread://thr_work001) updated.",
}, dispatchLookup, "thr_coord001");
if (omittedHistory.length !== 0) {
  throw new Error("Omitted historical tool calls must not fall back to prose scraping: " + JSON.stringify(omittedHistory));
}
const summaryDispatched = fns.extractDispatchedThreads({
  role: "assistant",
  tool_calls: [],
  tool_calls_count: 2,
  tool_calls_omitted: true,
  dispatched_threads: [
    { id: "thr_work001", title: "Stale title" },
    { id: "thr_coord001", title: "Coordinator" },
    { id: "thr_archived1", title: "Archived worker" },
    { id: "bad_id", title: "Invalid" },
  ],
  content: "Reloaded summary mentioning [Mentioned only](thread://thr_work003).",
}, dispatchLookup, "thr_coord001");
if (summaryDispatched.map((x) => `${x.id}:${x.title}`).join("|") !== "thr_work001:Failure predictor|thr_archived1:Archived worker") {
  throw new Error("dispatched_threads summary extraction failed: " + JSON.stringify(summaryDispatched));
}
const mergedDispatched = fns.extractDispatchedThreads({
  role: "assistant",
  dispatched_threads: [
    { id: "thr_work001", title: "Failure predictor" },
  ],
  tool_calls: [
    {
      name: "call_mcp_tool",
      parameters: { ToolName: "spawn_worker_thread", Arguments: { title: "Failure predictor" } },
      output: JSON.stringify({ thread_id: "thr_work001" }),
      status: "done",
    },
    {
      name: "call_mcp_tool",
      parameters: { ToolName: "message_worker_thread", Arguments: { thread_id: "thr_work002" } },
      output: JSON.stringify({ ok: true }),
      status: "done",
    },
  ],
  content: "Also mentioning [Mentioned only](thread://thr_work003).",
}, dispatchLookup, "thr_coord001");
if (mergedDispatched.map((x) => x.id).join(",") !== "thr_work001,thr_work002") {
  throw new Error("dispatched_threads + tool_calls deduplication failed: " + JSON.stringify(mergedDispatched));
}
const emptySummaryWithProse = fns.extractDispatchedThreads({
  role: "assistant",
  tool_calls: [],
  tool_calls_count: 1,
  tool_calls_omitted: true,
  dispatched_threads: [],
  content: "Resolved [Telemetry audit](thread://thr_work002).",
}, dispatchLookup, "thr_coord001");
if (emptySummaryWithProse.length !== 0) {
  throw new Error("Empty dispatched_threads must not fall back to prose scraping: " + JSON.stringify(emptySummaryWithProse));
}
const erroredDispatch = fns.extractDispatchedThreads({
  role: "assistant",
  tool_calls: [{
    name: "call_mcp_tool",
    parameters: { ToolName: "message_worker_thread", Arguments: { thread_id: "thr_work002" } },
    status: "error",
    error: "failed",
  }],
  content: "Tried messaging [Telemetry audit](thread://thr_work002).",
}, dispatchLookup, "thr_coord001");
if (erroredDispatch.length !== 0) {
  throw new Error("Errored dispatch calls must not render dispatch rows: " + JSON.stringify(erroredDispatch));
}
const mcpWrappedCodex = fns.extractDispatchedThreads({
  role: "assistant",
  tool_calls: [
    {
      name: "mcp__project-hub__spawn_worker_thread",
      parameters: { title: "Failure predictor" },
      output: JSON.stringify({ content: [{ type: "text", text: JSON.stringify({ thread_id: "thr_work001" }) }] }),
      status: "done",
    },
    {
      name: "spawn_worker_preview",
      parameters: { thread_id: "thr_work003" },
      output: JSON.stringify({ thread_id: "thr_work003" }),
      status: "done",
    },
  ],
  content: "Dispatched via Codex MCP wrapper.",
}, dispatchLookup, "thr_coord001");
if (mcpWrappedCodex.map((x) => x.id).join(",") !== "thr_work001") {
  throw new Error("MCP wrapped output / exact tool name matching failed: " + JSON.stringify(mcpWrappedCodex));
}

console.log("NODE_FRONTEND_TESTS_OK");
"""
        res = subprocess.run(
            ["node", "-e", harness, str(app_bundle_path()), str(APP_ROOT / "static" / "i18n.js"), str(STATIC_ROOT / "dom.js")],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
        self.assertIn("NODE_FRONTEND_TESTS_OK", res.stdout)

    def test_theme_palette_head_prepaint_and_project_color_system(self) -> None:
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        css = frontend_source("css")
        manifest = json.loads((APP_ROOT / "static" / "manifest.webmanifest").read_text(encoding="utf-8"))

        # Head prepaint & manifest match neutral Light (#ffffff) and Dark (#191919) --bg tokens.
        self.assertIn('<meta id="meta-theme-color" name="theme-color" content="#ffffff" />', html)
        self.assertIn('theme === "dark" ? "#191919" : "#ffffff"', html)
        self.assertEqual(manifest["background_color"], "#ffffff")
        self.assertEqual(manifest["theme_color"], "#ffffff")
        root_block = css.split(":root {", 1)[1].split("}", 1)[0]
        dark_block = css.split('[data-theme="dark"] {', 1)[1].split("}", 1)[0]
        self.assertIn("--bg: #ffffff;", root_block)
        self.assertIn("--bg: #191919;", dark_block)
        self.assertIn("--blue: #2563eb;", root_block)
        self.assertIn("--blue: #60a5fa;", dark_block)

        # The original 8 Auto presets define complete Light & Dark scoped tokens + indicator dots.
        presets = ("pine", "blue", "indigo", "violet", "rose", "amber", "teal", "stone")
        required_vars = (
            "--project-accent:",
            "--project-accent-hover:",
            "--project-accent-fg:",
            "--project-accent-soft:",
            "--project-accent-border:",
            "--project-accent-ring:",
            "--project-bubble-bg:",
            "--project-bubble-border:",
        )
        for preset in presets:
            light_sel = f':root[data-project-accent="{preset}"] {{'
            dark_sel = f':root[data-theme="dark"][data-project-accent="{preset}"] {{'
            self.assertIn(light_sel, css)
            self.assertIn(dark_sel, css)
            light_preset_block = css.split(light_sel, 1)[1].split("}", 1)[0]
            dark_preset_block = css.split(dark_sel, 1)[1].split("}", 1)[0]
            for var_name in required_vars:
                self.assertIn(var_name, light_preset_block, f"light {preset} missing {var_name}")
                self.assertIn(var_name, dark_preset_block, f"dark {preset} missing {var_name}")
            self.assertIn(f'[data-project-color="{preset}"]', css)
            self.assertIn(f'[data-theme="dark"] [data-project-color="{preset}"]', css)

        # User bubble & composer accents reference scoped --project-* tokens.
        user_bubble = css.split(".msg-wrap.role-user .msg-bubble {", 1)[1].split("}", 1)[0]
        self.assertIn("background: var(--project-bubble-bg);", user_bubble)
        self.assertIn("border: 1px solid var(--project-bubble-border);", user_bubble)
        composer_focus = css.split(".composer-box:focus-within {", 1)[1].split("}", 1)[0]
        self.assertIn("var(--project-accent-border)", composer_focus)
        self.assertIn("var(--project-accent-ring)", composer_focus)
        send_ready = css.split(".btn-send-circle.is-ready:not(:disabled) {", 1)[1].split("}", 1)[0]
        self.assertIn("background: var(--project-accent);", send_ready)
        self.assertIn("color: var(--project-accent-fg);", send_ready)

        # Accessible color picker exists in both Project Settings and Project Modal.
        for picker_id in ("pp-color-picker", "pf-color-picker"):
            self.assertRegex(html, rf'<div id="{picker_id}" class="project-color-picker" role="radiogroup"')
        i18n_js = (APP_ROOT / "static" / "i18n.js").read_text(encoding="utf-8")
        self.assertIn('"project.themeColorFailed": "Could not save project theme color: {msg}"', i18n_js)
        self.assertIn('"project.themeColorFailed": "无法保存项目主题色：{msg}"', i18n_js)

        # Node unit tests for authoritative theme_color resolution, cache sync, and picker settings merge.
        script = r"""
const fs = require("fs");
const assert = require("assert");
const src = [1, 2].map(i => fs.readFileSync(process.argv[i], "utf8")).join("\n");

function extractFn(name) {
  const start = src.indexOf(`function ${name}(`);
  if (start < 0) throw new Error(`Missing function ${name}`);
  let depth = 0, i = src.indexOf("{", start);
  for (; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}") {
      depth--;
      if (depth === 0) return src.slice(start, i + 1);
    }
  }
  throw new Error(`Unclosed function ${name}`);
}

const presetsStart = src.indexOf("const PROJECT_COLOR_PRESETS = [");
const presetsEnd = src.indexOf("];", presetsStart) + 2;
const storage = new Map();
const localStorage = {
  getItem: (k) => storage.has(k) ? storage.get(k) : null,
  setItem: (k, v) => storage.set(k, String(v)),
  removeItem: (k) => storage.delete(k),
};
const code = [
  src.slice(presetsStart, presetsEnd),
  ...src.match(/^  const (?:AUTO_PROJECT_COLORS|PROJECT_COLOR_IDS|PROJECT_COLORS_STORAGE_KEY) = [^\n]+;/gm),
  ...["readLocal", "writeLocal", "normalizeProjectColor", "normalizeCoordRunningMode", "readStoredProjectColors",
      "writeStoredProjectColor", "syncStoredProjectColors", "hashProjectColor",
      "resolveProjectColor", "projectColorRGB", "projectColorLuminance", "projectAccentPair", "acceptProjectPickerSettings"].map(extractFn),
  "return { PROJECT_COLOR_PRESETS, projectAccentPair, normalizeProjectColor, readStoredProjectColors, writeStoredProjectColor, syncStoredProjectColors, hashProjectColor, resolveProjectColor, acceptProjectPickerSettings };",
].join("\n\n");

const fns = new Function("localStorage", code)(localStorage);
const added = ["crimson", "coral", "gold", "cocoa", "lime", "mint", "sky", "orchid"];
assert.equal(fns.PROJECT_COLOR_PRESETS.length, 16);
for (const id of added) assert.equal(fns.normalizeProjectColor(id), id);
for (const preset of fns.PROJECT_COLOR_PRESETS) {
  assert.match(preset.hex, /^#[0-9a-f]{6}$/);
  if (!added.includes(preset.id)) assert.equal(fns.projectAccentPair(preset.id), null);
}
for (const theme of ["light", "dark"]) {
  const accents = added.map(id => fns.projectAccentPair(id)[theme]);
  assert.equal(new Set(accents).size, added.length);
}
assert.equal(fns.normalizeProjectColor(" #Ab02Cf "), "#ab02cf");
for (const unsafe of ["#aaa", "#abcdef00", "abcdef", "#xyzxyz", "#ffffff;display:none", "var(--accent)"]) {
  assert.equal(fns.normalizeProjectColor(unsafe), "");
  assert.equal(fns.projectAccentPair(unsafe), null);
}
assert.deepEqual(Array.from({length: 8}, (_, i) => fns.hashProjectColor("proj_" + i)),
  ["blue", "teal", "violet", "pine", "amber", "indigo", "stone", "rose"]);

// Compute contrast from the serialized shades, including rounding to 8-bit channels.
function luminance(hex) {
  const [r, g, b] = hex.slice(1).match(/../g).map(byte => {
    const c = parseInt(byte, 16) / 255;
    return c <= 0.04045 ? c / 12.92 : Math.pow((c + 0.055) / 1.055, 2.4);
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}
for (const color of [...added, "#000000", "#ffffff", "#777777", "#ffff00", "#0000ff", "#00ff00", "#ff00ff"]) {
  const { light, dark } = fns.projectAccentPair(color);
  assert.ok((luminance("#f2f2f1") + .05) / (luminance(light) + .05) >= 4.5, color);
  assert.ok((luminance(dark) + .05) / (luminance("#2b2b2b") + .05) >= 4.5, color);
}
fns.writeStoredProjectColor("proj_custom", "#00AA44");
assert.equal(fns.resolveProjectColor({ id: "proj_custom" }), "#00aa44");
fns.writeStoredProjectColor("proj_custom", "");
assert.equal(fns.normalizeProjectColor("  PINE "), "pine");
assert.equal(fns.normalizeProjectColor("blue"), "blue");
assert.equal(fns.normalizeProjectColor("chartreuse"), "");
assert.equal(fns.normalizeProjectColor("<script>"), "");
assert.equal(fns.normalizeProjectColor(null), "");

// Deterministic hash spreads across presets and stays stable for a given id.
const firstHash = fns.hashProjectColor("proj_alpha");
assert.equal(fns.hashProjectColor("proj_alpha"), firstHash);
assert.ok(fns.PROJECT_COLOR_PRESETS.some((p) => p.id === firstHash));
const distinct = new Set(Array.from({ length: 40 }, (_, i) => fns.hashProjectColor(`proj_${i}_seed`)));
assert.ok(distinct.size >= 6, `Expected spread across presets, got ${distinct.size}`);

// Resolution precedence:
// 1. Authoritative backend string theme_color (including "" for Auto) overrides localStorage.
// 2. Older backend without theme_color falls back to localStorage, then deterministic hash.
// 3. null -> stone.
assert.equal(fns.resolveProjectColor(null), "stone");
const legacyProject = { id: "proj_demo1", name: "Demo" };
const fallback = fns.resolveProjectColor(legacyProject);
assert.equal(fallback, fns.hashProjectColor("proj_demo1"));

fns.writeStoredProjectColor("proj_demo1", "violet");
assert.deepEqual(fns.readStoredProjectColors(), { proj_demo1: "violet" });
assert.equal(fns.resolveProjectColor(legacyProject), "violet");

// Explicit server theme_color takes priority over stale localStorage override.
assert.equal(fns.resolveProjectColor({ ...legacyProject, theme_color: "teal" }), "teal");
// Explicit server theme_color: "" (Auto) ALSO overrides stale localStorage override!
assert.equal(fns.resolveProjectColor({ ...legacyProject, theme_color: "" }), fallback);

// syncStoredProjectColors syncs server authoritative colors into localStorage prepaint cache,
// drops Auto ("") and deleted projects, and respects pending optimistic updates.
fns.writeStoredProjectColor("proj_deleted", "rose");
const pending = new Map([["proj_pending", { color: "amber" }]]);
const synced = fns.syncStoredProjectColors([
  { id: "proj_demo1", theme_color: "" },
  { id: "proj_keep", theme_color: "pine" },
  { id: "proj_pending", theme_color: "blue" },
], pending);
assert.deepEqual(synced, { proj_keep: "pine", proj_pending: "amber" });
assert.deepEqual(fns.readStoredProjectColors(), { proj_keep: "pine", proj_pending: "amber" });

// Older backend responses without theme_color leave localStorage untouched.
const preserved = fns.syncStoredProjectColors([{ id: "proj_legacy_only" }]);
assert.deepEqual(preserved, { proj_keep: "pine", proj_pending: "amber" });

// Syncing all-Auto authoritative projects clears localStorage cleanly.
fns.syncStoredProjectColors([{ id: "proj_keep", theme_color: "" }]);
assert.deepEqual(fns.readStoredProjectColors(), {});
assert.equal(localStorage.getItem("terrace_project_colors"), null);

// acceptProjectPickerSettings merges theme_color updates including resetting back to "".
const target = { id: "proj_1", name: "One", pinned: false, check_cmd: "", approval_mode: "standard", theme_color: "pine", updated_at: "2026-11-25T10:00:00Z" };
assert.equal(fns.acceptProjectPickerSettings(target, { ...target, theme_color: "blue", updated_at: "2026-11-25T10:00:01Z" }), true);
assert.equal(target.theme_color, "blue");
assert.equal(fns.acceptProjectPickerSettings(target, { ...target, theme_color: "", updated_at: "2026-11-25T10:00:02Z" }), true);
assert.equal(target.theme_color, "");
// Older timestamp is rejected.
assert.equal(fns.acceptProjectPickerSettings(target, { ...target, theme_color: "rose", updated_at: "2026-11-25T09:59:59Z" }), false);
assert.equal(target.theme_color, "");

// Invalid stored JSON or invalid values fail safely.
localStorage.setItem("terrace_project_colors", "{bad-json");
assert.deepEqual(fns.readStoredProjectColors(), {});
localStorage.setItem("terrace_project_colors", JSON.stringify({ proj_demo1: "bad", proj_ok: "rose" }));
assert.deepEqual(fns.readStoredProjectColors(), { proj_ok: "rose" });

// Clearing back to Auto removes the entry and deletes empty storage key.
fns.writeStoredProjectColor("proj_ok", "");
assert.deepEqual(fns.readStoredProjectColors(), {});
assert.equal(localStorage.getItem("terrace_project_colors"), null);

console.log("PROJECT_COLOR_TESTS_OK");
"""
        res = subprocess.run(
            ["node", "-e", script, str(app_bundle_path()), str(STATIC_ROOT / "dom.js")],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
        self.assertIn("PROJECT_COLOR_TESTS_OK", res.stdout)

    def test_live_project_unread_counts(self):
        script = r"""
const fs = require("fs"), assert = require("assert");
const src = fs.readFileSync("./static/app/data.js", "utf8");
const ws = fs.readFileSync("./static/app/ws.js", "utf8");
const schedule = ws.indexOf("scheduleProjectCountsRefresh(type)");
assert.ok(schedule >= 0 && schedule < ws.indexOf("if (data.project_id && data.project_id !== state.activeProjectId)"));
const state = { activeProjectId: "active", projects: [], bootHydratedFromSnapshot: true };
const picker = { revision: 0, listRequest: 0, appliedListRequest: 0 };
const noop = () => {};
let snapshot, timer, requests = 0;
const notify = new Function("state", "projectPicker", "apiJson", "setTimeout",
    "preserveNewerProjectPickerSettings", "updateSvp", "bootLoadInFlight", "syncProjectColorCache", "renderProjectPicker",
    src.slice(src.indexOf("let projectCountsTimer"), src.indexOf("function updateSvp(")) +
    "return scheduleProjectCountsRefresh;")(state, picker, async url => {
      assert.equal(url, "/api/projects");
      requests++;
      return { projects: snapshot };
    }, fn => { assert.ok(!timer); timer = fn; return 1; }, x => x, noop, false, noop, noop);
(async () => {
  const timeline = fs.readFileSync("./static/app/timeline.js", "utf8");
  const coord = { id: "coord", role: "coordinator", unread_count: 2 };
  const worker = { id: "worker", role: "worker", unread_count: 9 };
  state.threads = [coord, worker];
  state.readRequests = new Map();
  state.projects = [{ id: "active", unread_count: 2 }];
  const read = new Function("state", "apiJson", "scheduleProjectCountsRefresh", "applyThreadRead",
    timeline.slice(timeline.indexOf("async function requestThreadRead("), timeline.indexOf("function markVisibleThreadRead(")) +
    "return requestThreadRead;")(state, async url => ({
      thread: { ...(url.includes("/worker/") ? worker : coord), unread_count: 0 }
    }), notify, noop);
  const snap = { project: { ...state.projects[0] }, threads: [coord, worker] };
  const cacheEvent = new Function("state", "projectSnapshotCache",
    src.slice(src.indexOf("function applyWsEventToProjectSnapshot("), src.indexOf("function schedulePinnedProjectPrefetch(")) +
    "return applyWsEventToProjectSnapshot;")(state, new Map([["active", snap]]));
  cacheEvent("active", "thread.read", { thread_id: "worker", unread_count: 10 });
  assert.equal(snap.threads[1].unread_count, 10);
  assert.equal(snap.project.unread_count, 2);
  await read("worker", "m1");
  assert.ok(!timer);
  assert.equal(state.projects[0].unread_count, 2);
  snapshot = [{ id: "active", unread_count: 0 }];
  await read("coord", "m2");
  assert.ok(timer);
  timer();
  timer = null;
  await Promise.resolve();
  assert.equal(state.projects[0].unread_count, 0);
  notify("message.delta");
  assert.ok(!timer);
  for (const [event, active, background] of [
    ["thread.created", 0, 0], ["message.created", 0, 2], ["message.done", 1, 2],
    ["thread.read", 0, 2], ["thread.read", 0, 0], ["thread.read", 1, 2],
    ["thread.updated", 1, 0], ["thread.deleted", 0, 0],
  ]) {
    snapshot = [{ id: "active", unread_count: active }, { id: "pinned", unread_count: background }];
    const before = requests;
    notify(event);
    assert.ok(timer);
    notify("thread.updated");
    timer();
    timer = null;
    await Promise.resolve();
    assert.equal(requests, before + 1);
    assert.deepStrictEqual(state.projects, snapshot);
  }
})().catch(err => { console.error(err); process.exitCode = 1; });
"""
        subprocess.run(["node", "-e", script], check=True, cwd=APP_ROOT)

    def test_project_running_badge_uses_per_project_color_tokens(self) -> None:
        """Running thread count badges must use each project's own accent tokens, while attention pills stay amber."""
        css = frontend_source("css")

        running_block = css.split(".project-running-count {", 1)[1].split("}", 1)[0]
        self.assertIn("color: var(--project-accent);", running_block)
        self.assertIn("background: var(--project-accent-soft);", running_block)
        self.assertNotIn("var(--accent)", running_block)
        self.assertNotIn("var(--accent-soft)", running_block)

        attention_block = css.split(".attention-pill {", 1)[1].split("}", 1)[0]
        self.assertIn("background: var(--amber-soft);", attention_block)
        self.assertIn("color: var(--amber);", attention_block)
        self.assertNotIn("--project-accent", attention_block)

        presets = ("pine", "blue", "indigo", "violet", "rose", "amber", "teal", "stone")
        for preset in presets:
            for root_sel, scoped_sel in (
                (f':root[data-project-accent="{preset}"] {{', f'[data-project-color="{preset}"] {{'),
                (
                    f':root[data-theme="dark"][data-project-accent="{preset}"] {{',
                    f'[data-theme="dark"] [data-project-color="{preset}"] {{',
                ),
            ):
                root_block = css.split(root_sel, 1)[1].split("}", 1)[0]
                scoped_block = css.split(scoped_sel, 1)[1].split("}", 1)[0]
                for token in ("--project-accent", "--project-accent-soft"):
                    root_val = root_block.split(f"{token}:", 1)[1].split(";", 1)[0].strip()
                    scoped_val = scoped_block.split(f"{token}:", 1)[1].split(";", 1)[0].strip()
                    self.assertEqual(
                        scoped_val,
                        root_val,
                        f"{scoped_sel} {token} ({scoped_val}) != {root_sel} ({root_val})",
                    )

        script = r"""
const fs = require("fs");
const assert = require("assert");
const src = process.argv.slice(1).map(path => fs.readFileSync(path, "utf8")).join("\n");

function extractFn(name) {
  const start = src.indexOf(`function ${name}(`);
  assert.notEqual(start, -1, `missing ${name}`);
  let depth = 0, i = src.indexOf("{", start);
  for (; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}") { depth--; if (depth === 0) return src.slice(start, i + 1); }
  }
  throw new Error(`unterminated ${name}`);
}

const presetsStart = src.indexOf("const PROJECT_COLOR_PRESETS = [");
const presetsEnd = src.indexOf("];", presetsStart) + 2;
const storage = new Map();
const localStorage = {
  getItem: (k) => storage.has(k) ? storage.get(k) : null,
  setItem: (k, v) => storage.set(k, String(v)),
  removeItem: (k) => storage.delete(k),
};
const tr = (key, vars = {}) => `${key}:${vars.n ?? ""}`;

const code = [
  src.slice(presetsStart, presetsEnd),
  ...src.match(/^  const (?:AUTO_PROJECT_COLORS|PROJECT_COLOR_IDS|PROJECT_COLORS_STORAGE_KEY) = [^\n]+;/gm),
  "const pendingProjectColors = new Map();",
  ...["readLocal", "writeLocal", "escHtml", "normalizeProjectColor", "readStoredProjectColors",
      "hashProjectColor", "resolveProjectColor", "effectiveProjectForColor",
      "resolveDisplayProjectColor", "projectColorRGB", "projectColorLuminance", "projectAccentPair",
      "projectColorAttrs", "projectStatusBadges"].map(extractFn),
  `return {
    pendingProjectColors,
    hashProjectColor,
    resolveDisplayProjectColor,
    projectStatusBadges,
  };`,
].join("\n\n");

const api = new Function("localStorage", "tr", code)(localStorage, tr);

const customBadge = api.projectStatusBadges({ id: "proj_sky", theme_color: "#45AbEF", running_count: 1 });
assert.ok(customBadge.includes('data-project-color="#45abef" data-accent-pair'), customBadge);
assert.ok(customBadge.includes('--accent-light:') && customBadge.includes('--accent-dark:'), customBadge);
const pineBadges = api.projectStatusBadges({ id: "proj_pine", name: "Pine", theme_color: "pine", running_count: 2, needs_input_count: 1 });
assert.ok(!customBadge.includes("project-unread-count"));
assert.equal(api.projectStatusBadges({ unread_count: 0 }).trim(), "");
const unread = api.projectStatusBadges({ unread_count: 3 });
assert.ok(unread.includes('class="project-unread-count" aria-label="project.unreadCount:3" title="project.unreadCount:3">3</span>'));
assert.doesNotMatch(unread, /unread-badge|project-running-count|project-attention-count/);
const all = api.projectStatusBadges({ id: "p", running_count: 2, needs_input_count: 1, unread_count: 101 });
for (const kind of ["attention", "running", "unread"]) assert.ok(all.includes("project-" + kind + "-count"));
assert.ok(all.includes('title="project.unreadCount:101">99+</span>'));
assert.ok(pineBadges.includes('class="project-running-count" data-project-color="pine"'), pineBadges);
assert.ok(pineBadges.includes('>2</span>'), pineBadges);
assert.ok(pineBadges.includes('class="attention-pill project-attention-count"'), pineBadges);
assert.ok(!pineBadges.includes('project-attention-count" data-project-color='), pineBadges);

// Auto ("") falls back to deterministic hash color.
const autoColor = api.hashProjectColor("proj_auto");
const autoBadges = api.projectStatusBadges({ id: "proj_auto", name: "Auto", theme_color: "", running_count: 1, needs_input_count: 0 });
assert.ok(autoBadges.includes(`data-project-color="${autoColor}"`), autoBadges);

// Pending optimistic color takes precedence over stale project.theme_color.
api.pendingProjectColors.set("proj_pine", { color: "indigo" });
const pendingBadges = api.projectStatusBadges({ id: "proj_pine", name: "Pine", theme_color: "pine", running_count: 3, needs_input_count: 0 });
assert.ok(pendingBadges.includes('data-project-color="indigo"'), pendingBadges);
api.pendingProjectColors.clear();

console.log("RUNNING_BADGE_COLOR_TESTS_OK");
"""
        res = subprocess.run(
            ["node", "-e", script, str(app_bundle_path()), str(STATIC_ROOT / "dom.js")],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
        self.assertIn("RUNNING_BADGE_COLOR_TESTS_OK", res.stdout)

    def test_report_ask_matches_the_server_header_rule(self) -> None:
        """The frontend reads a report's decision exactly as internal/orchestrator reportAsk does, in linear time."""
        script = r"""
const fs = require("fs");
const assert = require("assert");
const src = fs.readFileSync(process.argv[1], "utf8");
const cases = JSON.parse(fs.readFileSync(process.argv[2], "utf8"));

function extractFn(name) {
  const start = src.indexOf(`function ${name}(`);
  assert.notEqual(start, -1, `missing ${name}`);
  let depth = 0, i = src.indexOf("{", src.indexOf(")", start));
  for (; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}") { depth--; if (depth === 0) return src.slice(start, i + 1); }
  }
  throw new Error(`unterminated ${name}`);
}
function extractConst(name) {
  const start = src.indexOf(`const ${name} = `);
  assert.notEqual(start, -1, `missing ${name}`);
  return src.slice(start, src.indexOf(";\n", start) + 2);
}

const { reportAsk } = new Function(`
  ${extractConst("REPORT_LABELS")}
  ${extractConst("REPORT_FIELD_LIMIT")}
  ${extractConst("NO_REPORT_ASK")}
  ${extractFn("reportFieldsValid")}
  ${extractFn("unwrapEmphasis")}
  ${extractFn("plainReportLine")}
  ${extractFn("reportAsk")}
  return { reportAsk };
`)();

assert.ok(cases.length >= 60);
for (const c of cases) assert.strictEqual(reportAsk(c.content), c.ask, c.name);
assert.strictEqual(reportAsk(undefined), "");

const header = "Outcome | Done\nCommit | None\nVerification | ok\nRisks | None\n";
for (const content of [
  header + "Needs from user | a" + " ".repeat(40000) + "b",
  header + "Needs from user | " + "*".repeat(40000) + "a",
  header + "Needs from user | " + ".".repeat(40000) + "a",
  "x".repeat(40000),
  "x".repeat(40000) + "\n" + header + "Needs from user | Ship it?",
  header + "Needs from user | Ship it?\n\n" + "Needs from user | x ".repeat(40000),
  "|".repeat(40000) + "x\n" + header + "Needs from user | Ship it?",
  "-".repeat(40000) + "x\n" + header + "Needs from user | Ship it?",
  "1".repeat(40000) + "x\n" + header + "Needs from user | Ship it?",
  " ".repeat(40000) + "x\n" + header + "Needs from user | Ship it?",
]) {
  const start = process.hrtime.bigint();
  reportAsk(content);
  const ms = Number(process.hrtime.bigint() - start) / 1e6;
  assert.ok(ms < 100, `reportAsk took ${ms} ms on ${content.length} chars`);
}
console.log("REPORT_ASK_PARITY_OK");
"""
        cases = APP_ROOT / "internal" / "orchestrator" / "testdata" / "report_ask_cases.json"
        res = subprocess.run(["node", "-e", script, str(app_bundle_path()), str(cases)], capture_output=True, text=True)
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertIn("REPORT_ASK_PARITY_OK", res.stdout)

    def test_report_ask_line_reads_only_the_first_block(self) -> None:
        """Jump to question marks the last line of the first block only when it is a labelled paragraph."""
        script = r"""
const fs = require("fs");
const assert = require("assert");
const src = fs.readFileSync(process.argv[1], "utf8");
function extractFn(name) {
  const start = src.indexOf(`function ${name}(`);
  assert.notEqual(start, -1, `missing ${name}`);
  let depth = 0, i = src.indexOf("{", src.indexOf(")", start));
  for (; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}") { depth--; if (depth === 0) return src.slice(start, i + 1); }
  }
  throw new Error(`unterminated ${name}`);
}
function extractConst(name) {
  const start = src.indexOf(`const ${name} = `);
  assert.notEqual(start, -1, `missing ${name}`);
  return src.slice(start, src.indexOf(";\n", start) + 2);
}

// Just enough DOM for reportAskLine: element trees, text nodes and ranges over a parent's children.
const text = (data) => ({ nodeType: 3, nodeName: "#text", textContent: data });
function el(tag, children = [], cls = "") {
  const node = {
    nodeType: 1, nodeName: tag, tagName: tag, childNodes: children,
    classList: { contains: (name) => cls.split(" ").includes(name) },
    get firstElementChild() { return children.find((child) => child.nodeType === 1) || null; },
    get textContent() { return children.map((child) => child.textContent).join(""); },
    querySelector(selector) {
      if (selector === ".msg-bubble") return children.find((child) => child.classList?.contains("msg-bubble")) || null;
      assert.strictEqual(selector, ":scope > .md-block, :scope > hr");
      return children.find((child) => child.classList?.contains("md-block") || child.tagName === "HR") || null;
    },
    querySelectorAll(selector) {
      assert.strictEqual(selector, ":scope > .md-block");
      return children.filter((child) => child.classList?.contains("md-block"));
    },
  };
  return node;
}
const br = () => el("BR");
const lines = (...rows) => rows.flatMap((row, i) => (i ? [br(), ...row] : row));
const block = (child) => el("DIV", [child], "md-block");
const row = (...blocks) => el("DIV", [el("DIV", blocks, "msg-bubble md-body")], "msg-wrap");
globalThis.Node = { TEXT_NODE: 3 };
globalThis.document = {
  createRange: () => ({
    setStart(node, offset) { this.node = node; this.startOffset = offset; },
    setEnd(node, offset) { this.endOffset = offset; },
    toString() { return this.node.childNodes.slice(this.startOffset, this.endOffset).map((n) => n.textContent).join(""); },
  }),
};
const { reportAskLine } = new Function(`
  ${extractConst("REPORT_LABELS")}
  ${extractFn("reportAskLine")}
  return { reportAskLine };
`)();

const header = (ask) => [
  [text("Outcome | Done")], [text("Commit | None")], [text("Verification | ok")], [text("Risks | None")],
  [text("Needs from user | "), el("STRONG", [text(ask)])],
];
const marked = (r) => { const found = reportAskLine(r); return found && [found.range.toString(), found.line.tagName]; };

assert.deepStrictEqual(marked(row(block(el("P", lines(...header("Ship it?")))))), ["Needs from user | Ship it?", "P"]);
assert.deepStrictEqual(marked(row(block(el("P", lines([text("Ran the tests.")], ...header("Ship it?")))))),
  ["Needs from user | Ship it?", "P"], "progress lines above the header");
const zh = [[text("结果 | 完成")], [text("提交 | 无")], [text("验证 | 通过")], [text("风险 | 无")], [text("需用户决定｜可以合并吗？")]];
assert.deepStrictEqual(marked(row(block(el("P", lines(...zh))))), ["需用户决定｜可以合并吗？", "P"]);

const fake = block(el("P", lines(...header("Wrong body line?"))));
for (const first of [
  el("DIV", [el("TABLE", [text("Field Value Needs from user Table ask?")])], "md-table-wrap"),
  el("PRE", [el("CODE", [text("Needs from user | x")])]),
  el("BLOCKQUOTE", [text("Needs from user | x")]),
  el("UL", [el("LI", [text("item")])]),
  el("H2", [text("Report")]),
]) {
  assert.strictEqual(reportAskLine(row(block(first), fake)), null, `first block ${first.tagName} must not reach a later paragraph`);
}
assert.strictEqual(reportAskLine(row(el("HR"), fake)), null, "a leading rule is not a paragraph");
assert.strictEqual(reportAskLine(row(block(el("P", lines(...header("Ship it?").slice(1)))))), null, "four lines are not a header");
const coded = header("Ship it?");
coded[0] = [el("CODE", [text("Outcome | Done")])];
assert.strictEqual(reportAskLine(row(block(el("P", lines(...coded))))), null, "a label inside code does not count");
assert.strictEqual(reportAskLine(row(block(el("P", lines([text("Outcome | Done")], [text("Commit | None")], [text("Risks | None")], [text("Verification | ok")], [text("Needs from user | x")]))))),
  null, "labels out of order");
assert.strictEqual(reportAskLine(row()), null);
console.log("REPORT_ASK_LINE_OK");
"""
        res = subprocess.run(["node", "-e", script, str(app_bundle_path())], capture_output=True, text=True)
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertIn("REPORT_ASK_LINE_OK", res.stdout)

    def test_ask_highlight_belongs_to_one_request_line(self) -> None:
        """A pane's ask mark goes away when its thread, request or source changes, or its line leaves the DOM."""
        script = r"""
const fs = require("fs");
const assert = require("assert");
const src = fs.readFileSync(process.argv[1], "utf8");
function extractFn(name) {
  const start = src.indexOf(`function ${name}(`);
  assert.notEqual(start, -1, `missing ${name}`);
  let depth = 0, i = src.indexOf("{", src.indexOf(")", start));
  for (; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}") { depth--; if (depth === 0) return src.slice(start, i + 1); }
  }
  throw new Error(`unterminated ${name}`);
}

const highlights = new Map();
globalThis.CSS = { highlights };
globalThis.Highlight = class extends Set {};
const { clearAskHighlight, markAsk, syncAskHighlight } = new Function(`
  const ASK_HIGHLIGHT = "terrace-ask";
  ${extractFn("clearAskHighlight")}
  ${extractFn("markAsk")}
  ${extractFn("syncAskHighlight")}
  return { clearAskHighlight, markAsk, syncAskHighlight };
`)();

const request = { id: "req_1", source_message_id: "msg_1" };
const pane = (threadId) => ({ activeThreadId: threadId, askMark: null });
const mark = (threadId) => ({
  range: { collapsed: false }, line: { isConnected: true }, threadId, requestId: "req_1", sourceMessageId: "msg_1",
});
const worker = pane("thr_w"), coordinator = pane("thr_c");
markAsk(worker, mark("thr_w"));
markAsk(coordinator, mark("thr_c"));
assert.strictEqual(highlights.get("terrace-ask").size, 2);

syncAskHighlight(worker, request);
syncAskHighlight(worker);
assert.ok(worker.askMark, "the same request keeps its mark");
syncAskHighlight(worker, { ...request, id: "req_2" });
assert.strictEqual(worker.askMark, null, "a new request drops the mark");
assert.strictEqual(highlights.get("terrace-ask").size, 1, "the other pane keeps its mark");

markAsk(worker, mark("thr_w"));
syncAskHighlight(worker, { ...request, source_message_id: "msg_2" });
assert.strictEqual(worker.askMark, null, "a request moved to another message drops the mark");

markAsk(worker, mark("thr_w"));
syncAskHighlight(worker, null);
assert.strictEqual(worker.askMark, null, "a resolved request drops the mark");

markAsk(worker, mark("thr_w"));
worker.activeThreadId = "thr_other";
syncAskHighlight(worker);
assert.strictEqual(worker.askMark, null, "another thread drops the mark");
worker.activeThreadId = "thr_w";

markAsk(worker, mark("thr_w"));
worker.askMark.line.isConnected = false;
syncAskHighlight(worker);
assert.strictEqual(worker.askMark, null, "a re-rendered line drops the mark");

markAsk(worker, mark("thr_w"));
worker.askMark.range.collapsed = true;
syncAskHighlight(worker);
assert.strictEqual(worker.askMark, null, "a collapsed range drops the mark");

markAsk(worker, mark("thr_w"));
markAsk(worker, null);
assert.strictEqual(worker.askMark, null, "a jump without a line drops the previous mark");
clearAskHighlight(coordinator);
assert.strictEqual(highlights.has("terrace-ask"), false, "the empty highlight is unregistered");
console.log("ASK_HIGHLIGHT_LIFECYCLE_OK");
"""
        res = subprocess.run(["node", "-e", script, str(app_bundle_path())], capture_output=True, text=True)
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertIn("ASK_HIGHLIGHT_LIFECYCLE_OK", res.stdout)

    def test_jump_to_question_marks_only_a_settled_matching_line(self) -> None:
        """jumpToQuestion marks the decision line only for a settled assistant report whose header states the card's question."""
        src = (APP_ROOT / "static" / "app" / "approvals.js").read_text(encoding="utf-8")
        jump = src.split("async function jumpToQuestion(", 1)[1].split("\n  async function ", 1)[0]
        self.assertIn('message?.role === "assistant" && message.status !== "streaming"', jump)
        self.assertIn("reportAsk(message.content) === current.question", jump)
        self.assertIn("markAsk(pane, null)", jump)
        render = src.split("function renderAttention(", 1)[1].split("\n  async function ", 1)[0]
        self.assertIn("syncAskHighlight(pane, show ? request : null)", render)
        nav = (APP_ROOT / "static" / "app" / "navigation.js").read_text(encoding="utf-8")
        reset = nav.split("function resetConversation(", 1)[1].split("\n  }\n", 1)[0]
        self.assertIn("clearAskHighlight(pane)", reset)
        hydrate = nav.split("async function hydratePane(", 1)[1].split("const search = ", 1)[0]
        self.assertIn("clearAskHighlight(pane)", hydrate)
        timeline = (APP_ROOT / "static" / "app" / "timeline.js").read_text(encoding="utf-8")
        patch = timeline.split("function updateStreamingMessageDom(", 1)[1].split("\n  }\n", 1)[0]
        self.assertIn("patchMessageDom(threadId, messageId, mode);", patch)
        self.assertIn("syncAskHighlight(pane)", patch)
        shell = (APP_ROOT / "static" / "app" / "shell.js").read_text(encoding="utf-8")
        self.assertIn("clearAskHighlight(pane);\n      renderChatHeader(pane);\n      if (pane.activeThreadId) renderMessages(pane);", shell)

    def test_silent_policy_approval_card_suppression(self) -> None:
        """project_policy auto-approvals must not render inline approval cards, while other states still render."""
        script = r"""
const fs = require("fs");
const assert = require("assert");
const src = fs.readFileSync(process.argv[1], "utf8");

function extractFn(name) {
  const start = src.indexOf(`function ${name}(`);
  assert.notEqual(start, -1, `missing ${name}`);
  let depth = 0, i = src.indexOf("{", src.indexOf(")", start));
  for (; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}") { depth--; if (depth === 0) return src.slice(start, i + 1); }
  }
  throw new Error(`unterminated ${name}`);
}

const code = `
  const approvalsByThread = new Map();
  ${extractFn("isSilentPolicyApproval")}
  ${extractFn("messageApprovals")}
  return { approvalsByThread, isSilentPolicyApproval, messageApprovals };
`;
const { approvalsByThread, isSilentPolicyApproval, messageApprovals } = new Function(code)();

const samples = [
  { id: "a_policy", thread_id: "thr_1", source_message_id: "msg_1", decision: "approved", decision_source: "project_policy" },
  { id: "a_pending", thread_id: "thr_1", source_message_id: "msg_1", decision: "", decision_source: "" },
  { id: "a_direct", thread_id: "thr_1", source_message_id: "msg_1", decision: "approved", decision_source: "direct" },
  { id: "a_rule", thread_id: "thr_1", source_message_id: "msg_1", decision: "approved", decision_source: "project_rule" },
  { id: "a_thread", thread_id: "thr_1", source_message_id: "msg_1", decision: "approved", decision_source: "thread" },
  { id: "a_denied", thread_id: "thr_1", source_message_id: "msg_1", decision: "denied", decision_source: "direct" },
  { id: "a_denied_policy", thread_id: "thr_1", source_message_id: "msg_1", decision: "denied", decision_source: "project_policy" },
  { id: "a_other_msg", thread_id: "thr_1", source_message_id: "msg_2", decision: "", decision_source: "" },
];
approvalsByThread.set("thr_1", new Map(samples.map((a) => [a.id, a])));

assert.equal(isSilentPolicyApproval(samples[0]), true);
for (const sample of samples.slice(1)) {
  assert.equal(isSilentPolicyApproval(sample), false, sample.id);
}
const visible = messageApprovals({ id: "msg_1", thread_id: "thr_1" }).map((a) => a.id);
assert.deepEqual(visible, ["a_pending", "a_direct", "a_rule", "a_thread", "a_denied", "a_denied_policy"]);
console.log("SILENT_POLICY_APPROVAL_OK");
"""
        res = subprocess.run(
            ["node", "-e", script, str(app_bundle_path())],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
        self.assertIn("SILENT_POLICY_APPROVAL_OK", res.stdout)

    def test_session_image_gallery(self) -> None:
        html = (STATIC_ROOT / "index.html").read_text(encoding="utf-8")
        i18n = (STATIC_ROOT / "i18n.js").read_text(encoding="utf-8")
        for control, key in (("prev", "previous"), ("next", "next"), ("counter", "position")):
            line = next(line for line in html.splitlines() if f'id="img-modal-{control}"' in line)
            self.assertIn("hidden", line)
            for attr in ("title", "aria"):
                self.assertIn(f'data-i18n-{attr}="image.{key}"', line)
            self.assertEqual(i18n.count(f'"image.{key}":'), 2)

        script = r"""
const assert = require("node:assert/strict");
const fs = require("node:fs");
const nodes = {};
const $ = id => nodes[id] ??= {
  id, focus() { document.activeElement = this; },
  classList: { toggle(name, hidden) { nodes[id].hidden = hidden; } },
  setAttribute(key, value) { this[key] = value; },
};
const listeners = new Map();
global.document = {
  addEventListener: (key, fn) => listeners.set(key, fn),
  removeEventListener: (key, fn) => assert.ok(listeners.get(key) === fn && listeners.delete(key)),
  querySelector: () => null, querySelectorAll: () => [$("modal-image")],
};
global.window = { TerraceDOM: { $ } };
require("./static/preview.js");
const preview = window.createTerracePreview({ tr: () => "Image", openModal() {} });
const source = fs.readFileSync("static/app/message-element.js", "utf8");
const open = new Function("preview", source.slice(source.indexOf("const IMAGE_SCOPE"),
    source.indexOf("async function handleMarkdownAction")) + "return openMessageImage;")(preview);
const scope = { querySelectorAll: () => [first, foreign, second, last] };
function button(name, parent = scope) {
  return { dataset: { imgTitle: name, imgUrl: "same", imgDl: name + "/download" },
    closest: () => parent, isConnected: true, checkVisibility: () => true,
    focus() { document.activeElement = this; } };
}
const first = button("first"), second = button("second"), last = button("last"), foreign = button("other", {});
const key = (key, typing = false) => listeners.get("keydown")({
  key, target: { closest: () => typing }, preventDefault() {},
});
function check(position, title) {
  assert.equal($("img-modal-counter").textContent, position + " / 3");
  assert.equal($("img-modal-title").textContent, title);
  assert.equal($("img-modal-preview").alt, title);
  assert.equal($("img-modal-download").href, title + "/download");
  assert.equal($("img-modal-download").download, title);
  for (const id of ["prev", "next", "counter"]) assert.equal($("img-modal-" + id).hidden, false);
  for (const [id, bound] of [["prev", 1], ["next", 3]]) {
    const btn = $("img-modal-" + id);
    assert.equal(btn.disabled, position === bound);
    assert.equal(btn["aria-disabled"], String(btn.disabled));
  }
}
document.activeElement = first;
open(second);
key("ArrowRight", true);
check(2, "second");
key("ArrowLeft"); key("ArrowLeft");
check(1, "first");
key("ArrowRight"); key("ArrowRight"); key("ArrowRight");
check(3, "last");
preview.closeImage();
assert.equal(document.activeElement, last);
assert.equal(listeners.size, 0);
open(first);
key("ArrowRight");
second.isConnected = false;
preview.closeImage();
assert.equal(document.activeElement, last);
preview.openImage({imgUrl: "solo.png", imgDl: "download"});
assert.equal($("img-modal-preview").src, "solo.png");
assert.equal($("img-modal-download").href, "download");
for (const id of ["prev", "next", "counter"]) assert.equal($("img-modal-" + id).hidden, true);
preview.closeImage();
"""
        subprocess.run(["node", "-e", script], cwd=APP_ROOT, check=True)

    def test_image_preview_zoom_markup_styles_and_i18n(self) -> None:
        """Image preview modals share safe fit/zoom stage markup, CSS safeguards, and EN/ZH i18n."""
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        css = frontend_source("css")
        i18n_src = (APP_ROOT / "static" / "i18n.js").read_text(encoding="utf-8")

        modal = html.split('<div id="modal-image" class="modal-backdrop hidden">', 1)[1].split("<!-- Modal: Workspace Diff -->", 1)[0]
        self.assertIn("modal-image-card", modal)
        self.assertIn('role="dialog"', modal)
        self.assertIn('aria-modal="true"', modal)
        self.assertIn('id="img-modal-stage"', modal)
        self.assertIn('class="preview-img-stage"', modal)
        self.assertIn('class="preview-img-toolbar"', modal)
        self.assertIn('class="preview-img-wrap"', modal)
        self.assertIn('class="preview-img-canvas"', modal)
        self.assertIn('id="img-modal-preview"', modal)
        self.assertNotIn('style="align-items:center"', modal)
        for action in ("out", "in", "fit", "actual"):
            self.assertIn(f'data-zoom-action="{action}"', modal)

        lightbox_block = css.split(".lightbox-img {", 1)[1].split("}", 1)[0]
        self.assertNotIn("70vh", lightbox_block)
        self.assertIn("max-width: 100%", lightbox_block)
        self.assertIn("max-height: 100%", lightbox_block)
        self.assertIn("object-fit: contain", lightbox_block)

        wrap_block = css.split(".preview-img-wrap {", 1)[1].split("}", 1)[0]
        self.assertIn("min-height: 0", wrap_block)
        self.assertIn("min-width: 0", wrap_block)
        self.assertIn(".fp-body.is-image-preview", css)
        self.assertIn("::-webkit-scrollbar-corner", css)

        for key in (
            "image.zoomControls",
            "image.zoomOut",
            "image.zoomIn",
            "image.zoomFit",
            "image.zoomFitTitle",
            "image.zoomActual",
            "image.zoomActualTitle",
            "image.clickToZoom",
            "image.clickToFit",
        ):
            self.assertGreaterEqual(i18n_src.count(f'"{key}"'), 2, key)

        self.run_frontend_node(r"""
const html = renderImagePreviewStageHtml("/api/projects/p1/files/raw?path=a.png", 'Tall "Portrait" <1>');
assert.match(html, /class="preview-img-stage" data-zoom-mode="fit"/);
assert.match(html, /data-zoom-action="out"/);
assert.match(html, /data-zoom-action="in"/);
assert.match(html, /data-zoom-action="fit"/);
assert.match(html, /data-zoom-action="actual"/);
assert.match(html, /class="preview-img-wrap" tabindex="0"/);
assert.match(html, /class="preview-img-canvas"/);
assert.match(html, /alt="Tall &quot;Portrait&quot; &lt;1&gt;"/);
""")

    def test_coordinator_default_steer_markup_i18n_and_logic(self) -> None:
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        css = frontend_source("css")
        i18n_src = (APP_ROOT / "static" / "i18n.js").read_text(encoding="utf-8")

        # Project Settings field placed right below #pp-approval-mode-field.
        self.assertRegex(
            html,
            r'(?s)id="pp-approval-mode-field".*?id="pp-approval-mode-help"[^>]*></span>\s*</div>'
            r'\s*<div id="pp-coord-running-mode-field" class="field">'
            r'\s*<label for="pp-coord-running-mode" data-i18n="project\.coordRunningMode">.*?</label>'
            r'\s*<select id="pp-coord-running-mode" class="select-input" aria-describedby="pp-coord-running-mode-help">'
            r'\s*<option value="steer" data-i18n="project\.coordRunningModeSteer">.*?</option>'
            r'\s*<option value="queue" data-i18n="project\.coordRunningModeQueue">.*?</option>'
            r'\s*</select>'
            r'\s*<span id="pp-coord-running-mode-help" class="workspace-root-hint" aria-live="polite"></span>',
        )
        self.assertIn(".btn-send-circle.is-steer-mode:not(.is-ready):not(:disabled)", css)
        for key in (
            "project.coordRunningMode",
            "project.coordRunningModeSteer",
            "project.coordRunningModeQueue",
            "project.coordRunningModeSteerHelp",
            "project.coordRunningModeQueueHelp",
            "project.coordRunningModeSavedToast",
            "project.coordRunningModeFailedToast",
            "composer.steerSendTitle",
        ):
            self.assertEqual(i18n_src.count(f'"{key}":'), 2, f"Missing EN/ZH pair for {key}")

        # Node test using full app.js harness for acceptProjectPickerSettings, composerKeyAction, and coordSteerDefault.
        self.run_frontend_node(r"""
assert.equal(normalizeCoordRunningMode("steer"), "steer");
assert.equal(normalizeCoordRunningMode("queue"), "queue");
assert.equal(normalizeCoordRunningMode(""), "steer");
assert.equal(normalizeCoordRunningMode("invalid"), "steer");

const proj = {
  id: "proj_1", name: "Demo", pinned: false, check_cmd: "",
  approval_mode: "auto_all", coordinator_running_mode: "steer", theme_color: "",
  updated_at: "2026-11-25T10:00:00Z",
};
assert.equal(acceptProjectPickerSettings(proj, { ...proj, coordinator_running_mode: "queue", updated_at: "2026-11-25T10:00:01Z" }), true);
assert.equal(proj.coordinator_running_mode, "queue");
assert.equal(acceptProjectPickerSettings(proj, { ...proj, coordinator_running_mode: "steer", updated_at: "2026-11-25T09:59:59Z" }), false);
assert.equal(proj.coordinator_running_mode, "queue");
assert.equal(acceptProjectPickerSettings(proj, { ...proj, coordinator_running_mode: "steer", updated_at: "2026-11-25T10:00:02Z" }), true);
assert.equal(proj.coordinator_running_mode, "steer");

const coordThread = { id: "thr_coord", role: "coordinator", status: "running" };
const coordPending = { id: "thr_coord_pending", role: "coordinator", status: "running", pending_request: { id: "req_1" } };
const workerThread = { id: "thr_worker", role: "worker", status: "running" };
assert.equal(isCoordinatorSteerDefault(coordThread, proj), true);
assert.equal(composerRunningSendMode(coordThread, proj), "steer");
assert.equal(composerRunningSendMode(coordPending, proj), "queue");
assert.equal(composerRunningSendMode({ ...coordThread, channel_running_mode: "queue" }, proj), "queue");
assert.equal(composerRunningSendMode({ ...coordThread, channel_running_mode: "steer" },
  { ...proj, coordinator_running_mode: "queue" }), "steer");
assert.equal(isCoordinatorSteerDefault(workerThread, proj), false);
assert.equal(composerRunningSendMode(workerThread, proj), "steer");
assert.equal(composerRunningSendMode({ ...workerThread, pending_request: { owner: "coordinator", status: "pending" } }, proj), "queue");
assert.equal(composerRunningSendMode({ ...workerThread, pending_request: { status: "answering" } }, proj), "queue");
assert.equal(isCoordinatorSteerDefault(coordThread, { ...proj, coordinator_running_mode: "queue" }), false);
assert.equal(composerRunningSendMode(coordThread, { ...proj, coordinator_running_mode: "queue" }), "queue");

const draft = { value: "redirect now", selectionStart: 12, selectionEnd: 12 };
assert.equal(composerKeyAction({ key: "Enter" }, true, draft, "steer"), "steer");
assert.equal(composerKeyAction({ key: "Enter", ctrlKey: true }, true, draft, "steer"), "steer");
assert.equal(composerKeyAction({ key: "Enter", metaKey: true }, true, draft, "steer"), "steer");
assert.equal(composerKeyAction({ key: "Enter", shiftKey: true }, true, draft, "steer"), null);
assert.equal(composerKeyAction({ key: "Enter", isComposing: true }, true, draft, "steer"), null);
assert.equal(composerKeyAction({ key: "ArrowUp" }, true, { value: "", selectionStart: 0, selectionEnd: 0 }, "steer"), "recall");
assert.equal(composerKeyAction({ key: "Enter" }, true, draft, "queue"), "queue");
assert.equal(composerShortcut({ key: "Enter" }, false, "steer"), "auto");
""")

    def test_reading_settings_prepaint_and_device_preference(self):
        self.run_frontend_node(r"""
const html = fs.readFileSync("static/index.html", "utf8");
const head = html.split('<link rel="stylesheet"')[0];
const prepaint = head.match(/<script>([\s\S]*?)<\/script>/)[1];
for (const [id, key, attr, first, last] of [
  ["settings-font-size", "terrace_font_size", "fontSize", "compact", "large"],
  ["settings-content-width", "terrace_content_width", "contentWidth", "wide", "full"],
]) {
  const select = {};
  const root = sandbox.document.documentElement;
  sandbox.document.getElementById = name => name === id ? select : {};
  let saved, writes = 0, storage;
  sandbox.localStorage = {
    getItem: k => k === key ? saved : null,
    setItem(k, value) { assert.equal(k, key); saved = value; writes++; },
  };
  win.addEventListener = (type, fn) => { if (type === "storage") storage = fn; };
  for (const value of [null, "invalid", first, "standard", last]) {
    saved = value;
    root.dataset = {};
    vm.runInNewContext(prepaint, sandbox);
    assert.equal(root.dataset[attr], [first, last].includes(value) ? value : "standard");
  }
  win.helpers.wireReadingSetting(id, key, attr, [first, last]);
  assert.equal(select.value, last);
  assert.equal(writes, 0);
  for (const value of [first, last, "standard"]) {
    select.value = value;
    select.onchange();
    assert.equal(root.dataset[attr], value);
    assert.equal(saved, value);
  }
  storage({key, newValue: last, storageArea: sandbox.localStorage});
  storage({key: "terrace_theme", newValue: "dark"});
  assert.equal(select.value, last);
  assert.equal(root.dataset[attr], last);
  for (const event of [{key, newValue: "invalid"}, {key, newValue: null}, {key: null, newValue: null}]) {
    storage({key, newValue: first});
    storage(event);
    assert.equal(select.value, "standard");
    assert.equal(root.dataset[attr], "standard");
  }
  assert.equal(writes, 3);
  sandbox.localStorage = { getItem() { throw Error("blocked"); }, setItem() { throw Error("blocked"); } };
  root.dataset = {};
  vm.runInNewContext(prepaint, sandbox);
  assert.equal(root.dataset[attr], "standard");
  select.value = last;
  select.onchange();
  assert.equal(root.dataset[attr], last);
}
""")

    def test_content_width_styles_and_labels(self):
        css = frontend_source("css")
        html = (APP_ROOT / "static/index.html").read_text()
        labels = (APP_ROOT / "static/i18n.js").read_text()
        self.assertRegex(html, r'id="settings-content-width"[^>]*autocomplete="off"')
        for key in ("contentWidth", "contentWidthHelp", "widthStandard", "widthWide", "widthFull"):
            for locale in labels.split("    zh: {"):
                self.assertEqual(locale.count(f'"settings.{key}":'), 1)
            self.assertIn(f'data-i18n="settings.{key}"', html)
        for width, sizes in {
            "standard": [(880, 720), (820, 680), (940, 760)],
            "wide": [(1120, 880), (1060, 840), (1180, 920)],
            "full": [("100%", 960)],
        }.items():
            for size, (column, bubble) in zip(("standard", "compact", "large"), sizes):
                selector = ":root"
                if width != "standard":
                    selector += f'[data-content-width="{width}"]'
                if size != "standard":
                    selector += f'[data-font-size="{size}"]'
                limit = column if width == "full" else f"{column}px"
                self.assertRegex(css, re.escape(selector) + r"\s*\{\s*" +
                                 rf"--conversation-max-width: {limit};\s*--user-bubble-max-width: {bubble}px;")

    def test_theme_settings_only_markup_i18n_and_prepaint(self) -> None:
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        css = frontend_source("css")
        js = frontend_source("js")
        i18n_js = (APP_ROOT / "static" / "i18n.js").read_text(encoding="utf-8")

        # 1. The sidebar top no longer carries a theme picker; Settings -> General is the one place.
        sidebar_top = html.split('<div class="sidebar-top">', 1)[1].split("<!-- Project Selector -->", 1)[0]
        for gone in ("btn-theme", "theme-picker", "theme-icon", "menuitemradio", "data-theme-pref="):
            self.assertNotIn(gone, sidebar_top)
        self.assertNotIn('id="btn-theme"', html)
        self.assertNotIn('id="theme-picker-menu"', html)
        for gone in ("btn-theme", "theme-picker", "ThemePicker", "theme-icon"):
            self.assertNotIn(gone, js, gone)
            self.assertNotIn(gone, css, gone)
        settings = html.split('id="settings-theme"', 1)[1].split("</div>", 1)[0]
        self.assertEqual(settings.count("data-setting-theme="), 3)
        for pref, i18n_key in (("system", "theme.system"), ("light", "theme.light"), ("dark", "theme.dark")):
            self.assertRegex(settings, rf'data-setting-theme="{pref}"[^>]*data-i18n="{i18n_key}"')
        emoji_re = re.compile(r"[\U0001F300-\U0001FAFF\u2600-\u26FF\u2700-\u27BF]")
        self.assertIsNone(emoji_re.search(sidebar_top), sidebar_top)
        for needle in (
            '"theme.menuAria": "Theme"',
            '"theme.label": "Theme: {mode}"',
            '"theme.system": "Follow system"',
            '"theme.light": "Light"',
            '"theme.dark": "Dark"',
            '"theme.unknown": "Unknown theme. Use system, light or dark."',
            '"theme.menuAria": "主题"',
            '"theme.label": "主题：{mode}"',
            '"theme.system": "跟随系统"',
            '"theme.light": "浅色"',
            '"theme.dark": "深色"',
            '"theme.unknown": "未知主题，请使用 系统、浅色 或 深色。"',
            '"slash.themeArg": "system|light|dark"',
            '"slash.themeArg": "系统|浅色|深色"',
        ):
            self.assertIn(needle, i18n_js)
            self.assertIsNone(emoji_re.search(needle), needle)

        # 2. Execute the actual <head> inline prepaint script across system / light / dark / missing / unknown / legacy.
        head_match = re.search(r"<head>.*?<script>(.*?)</script>", html, re.S)
        self.assertIsNotNone(head_match)
        prepaint_src = head_match.group(1)
        prepaint_harness = r"""
const assert = require("node:assert/strict");
const vm = require("node:vm");
const prepaint = process.argv[1];

function runPrepaint({ stored = {}, prefersDark = false }) {
  const meta = { content: "#ffffff" };
  const rootEl = { dataset: {} };
  const sandbox = {
    localStorage: {
      getItem: (k) => (Object.prototype.hasOwnProperty.call(stored, k) ? stored[k] : null),
    },
    matchMedia: (q) => ({ matches: q.includes("dark") ? prefersDark : !prefersDark }),
    document: {
      documentElement: rootEl,
      getElementById: (id) => (id === "meta-theme-color" ? meta : null),
    },
  };
  vm.runInNewContext(prepaint, sandbox);
  return { pref: rootEl.dataset.themePref, theme: rootEl.dataset.theme, meta: meta.content };
}

assert.deepEqual(runPrepaint({ stored: {}, prefersDark: true }), { pref: "system", theme: "dark", meta: "#191919" });
assert.deepEqual(runPrepaint({ stored: {}, prefersDark: false }), { pref: "system", theme: "light", meta: "#ffffff" });
assert.deepEqual(runPrepaint({ stored: { terrace_theme: "system" }, prefersDark: true }), { pref: "system", theme: "dark", meta: "#191919" });
assert.deepEqual(runPrepaint({ stored: { terrace_theme: "system" }, prefersDark: false }), { pref: "system", theme: "light", meta: "#ffffff" });
assert.deepEqual(runPrepaint({ stored: { terrace_theme: "invalid" }, prefersDark: true }), { pref: "system", theme: "dark", meta: "#191919" });
assert.deepEqual(runPrepaint({ stored: { terrace_theme: "light" }, prefersDark: true }), { pref: "light", theme: "light", meta: "#ffffff" });
assert.deepEqual(runPrepaint({ stored: { terrace_theme: "dark" }, prefersDark: false }), { pref: "dark", theme: "dark", meta: "#191919" });
assert.deepEqual(runPrepaint({ stored: { agy_projects_theme: "dark" }, prefersDark: false }), { pref: "dark", theme: "dark", meta: "#191919" });
for (const [stored, expected] of [
  [{}, undefined], [{ terrace_sidebar_collapsed: "0" }, undefined], [{ terrace_sidebar_collapsed: "yes" }, undefined],
  [{ terrace_sidebar_collapsed: "1" }, "1"],
]) {
  const rootEl = { dataset: {} };
  vm.runInNewContext(prepaint, {
    localStorage: { getItem: (k) => (Object.prototype.hasOwnProperty.call(stored, k) ? stored[k] : null) },
    document: { documentElement: rootEl, getElementById: () => ({ content: "" }) },
  });
  assert.equal(rootEl.dataset.sidebarCollapsed, expected);
}
// Storage that throws leaves the sidebar open and does not stop the theme prepaint.
{
  const rootEl = { dataset: {} };
  vm.runInNewContext(prepaint, {
    localStorage: { getItem: () => { throw new Error("blocked"); } },
    document: { documentElement: rootEl, getElementById: () => ({ content: "" }) },
  });
  assert.equal(rootEl.dataset.sidebarCollapsed, undefined);
  assert.equal(rootEl.dataset.themePref, "system");
}
console.log("PREPAINT_OK");
"""
        prepaint_res = subprocess.run(
            ["node", "-e", prepaint_harness, prepaint_src],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(prepaint_res.returncode, 0, prepaint_res.stderr + prepaint_res.stdout)
        self.assertIn("PREPAINT_OK", prepaint_res.stdout)

        # 3. Test app.js theme helpers in Node VM.
        self.run_frontend_node(r"""
assert.equal(normalizeThemePref("system"), "system");
assert.equal(normalizeThemePref("light"), "light");
assert.equal(normalizeThemePref("dark"), "dark");
assert.equal(normalizeThemePref(""), "system");
assert.equal(normalizeThemePref(null), "system");
assert.equal(normalizeThemePref("sepia"), "system");

assert.equal(resolveEffectiveTheme("system", true), "dark");
assert.equal(resolveEffectiveTheme("system", false), "light");
assert.equal(resolveEffectiveTheme("light", true), "light");
assert.equal(resolveEffectiveTheme("dark", false), "dark");

assert.equal(parseThemeSlashArgument("system"), "system");
assert.equal(parseThemeSlashArgument("AUTO"), "system");
assert.equal(parseThemeSlashArgument("跟随系统"), "system");
assert.equal(parseThemeSlashArgument("light"), "light");
assert.equal(parseThemeSlashArgument("浅色"), "light");
assert.equal(parseThemeSlashArgument("dark"), "dark");
assert.equal(parseThemeSlashArgument("深色"), "dark");
assert.equal(parseThemeSlashArgument("bogus"), null);
assert.equal(parseThemeSlashArgument(""), null);

assert.equal(nextThemePrefForToggle("system", false), "dark");
assert.equal(nextThemePrefForToggle("dark", false), "light");
assert.equal(nextThemePrefForToggle("light", false), "system");
assert.equal(nextThemePrefForToggle("system", true), "light");
assert.equal(nextThemePrefForToggle("light", true), "dark");
assert.equal(nextThemePrefForToggle("dark", true), "system");
""")

    def test_ws_thread_changes_keep_sidebar_position(self) -> None:
        ws = (STATIC_ROOT / "app/ws.js").read_text(encoding="utf-8")
        for event in ("thread.updated", "thread.deleted"):
            with self.subTest(event=event):
                handler = ws.split(f'else if (type === "{event}") {{', 1)[1].split('\n      } else if', 1)[0]
                self.assertRegex(handler, r"selectThread\(\w+\.id, \{ revealSidebar: false \}\)")

    def test_thread_selection_reveals_only_explicit_sidebar_targets(self) -> None:
        script = r"""
const assert = require("node:assert/strict");
const src = require("fs").readFileSync(process.argv[1], "utf8");
const thread = { id: "worker", role: "worker" };
const state = { threads: [thread], bootHydratedFromSnapshot: true };
const conversationPanes = { coordinator: {}, worker: { activeThreadId: thread.id } };
const shared = {};
const noop = () => {};
const ensureProjectsMode = noop, setWorkerThreadsOpen = noop, ownerCoordinator = noop, getActiveThread = noop;
let selectionClosed = 0;
const closeSelectionToolbar = () => selectionClosed++;
const rememberWorker = noop, layoutConversations = noop, writeThreadLocation = noop;
const setNotesFront = noop, isDiffModalOpen = noop;
const calls = [];
const renderSidebarThreads = () => calls.push("render");
const revealOpenSidebarThread = id => calls.push(id);
const select = eval("(" + src.slice(src.indexOf("async function selectThread("),
    src.indexOf("async function openThreadLocation(")).trim() + ")");
(async () => {
  await select(thread.id, { revealSidebar: false });
  assert.equal(selectionClosed, 1);
  assert.deepEqual(calls, ["render"]);
  await select(thread.id);
  assert.deepEqual(calls, ["render", "render", thread.id]);
})().catch(error => { console.error(error); process.exitCode = 1; });
"""
        subprocess.run(["node", "-e", script, str(STATIC_ROOT / "app/navigation.js")], check=True)

    def test_return_project_worker_resolution_and_resolved_indicator(self) -> None:
        """resolveDesktopWorkerId skips resolved saved workers and resolved-section signals open resolved threads."""
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        css = frontend_source("css")
        js = frontend_source("js")

        resolved_markup = html.split('<details id="resolved-section"', 1)[1].split("</details>", 1)[0]
        for token in (
            'id="resolved-label"',
            'id="resolved-open-indicator"',
            'class="resolved-open-dot"',
            'id="resolved-open-title"',
        ):
            self.assertIn(token, resolved_markup)

        collapsed_rule = css.split(".resolved-section:not([open]) > summary.has-open-thread {", 1)[1].split("}", 1)[0]
        for decl in ("background: var(--bg-card);", "border-color: var(--border);", "box-shadow: var(--shadow-xs);", "color: var(--text);"):
            self.assertIn(decl, collapsed_rule)
        collapsed_active_rule = css.split(".resolved-section:not([open]) > summary.has-open-thread.is-active-open {", 1)[1].split("}", 1)[0]
        self.assertIn("border-color: var(--border-strong);", collapsed_active_rule)
        self.assertIn(".resolved-section[open] > summary .resolved-open-indicator", css)
        self.assertIn(".resolved-open-dot", css)
        self.assertIn(".thread-item.is-resolved.is-open-thread .thread-name", css)

        # Static wiring checks in app.js
        render_sidebar_fn = js.split("  function renderSidebarThreads()", 1)[1].split("  let recentThreadsTimer", 1)[0]
        self.assertIn('resolvedSummary?.classList.toggle("has-open-thread", hasOpenResolved);', render_sidebar_fn)
        self.assertIn('resolvedSummary?.classList.toggle("is-active-open", openResolvedActive);', render_sidebar_fn)
        self.assertIn("resolvedOpenIndicator", render_sidebar_fn)

        select_fn = js.split("  async function selectThread(", 1)[1].split("  async function openThreadLocation(", 1)[0]
        self.assertIn("rememberWorker(state.activeProjectId, getActiveThread(worker))", select_fn)

        # Functional Node checks for resolveDesktopWorkerId
        script = r"""
const fs = require("fs");
const assert = require("assert");
const src = fs.readFileSync(process.argv[1], "utf8");

function extractFn(name) {
  const start = src.indexOf(`function ${name}(`);
  assert.notEqual(start, -1, `missing ${name}`);
  let depth = 0, i = src.indexOf("{", src.indexOf(")", start));
  for (; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}") { depth--; if (depth === 0) return src.slice(start, i + 1); }
  }
  throw new Error(`unterminated ${name}`);
}

const code = `
  const STATUS_RANK = { waiting_user: 0, running: 1, error: 2, done: 3, idle: 4, resolved: 5 };
  const prefs = new Map();
  const readPreference = (k) => (prefs.has(k) ? prefs.get(k) : null);
  const writePreference = (k, v) => { if (v === null || v === undefined) prefs.delete(k); else prefs.set(k, String(v)); };
  const state = { threads: [] };
  const desktopConversations = { matches: true };
  const history = { state: null };
  const projectSnapshotCache = new Map();
  const localStorage = { get length() { return prefs.size; }, key: i => "terrace_" + [...prefs.keys()][i] };
  const readLocal = key => readPreference(key.slice(8));
  const writeLocal = (key, value) => writePreference(key.slice(8), value);
  ${extractFn("ownerCoordinator")}
  ${extractFn("defaultCoordinator")}
  ${extractFn("pendingUserRequest")}
  ${extractFn("needsUserInput")}
  ${extractFn("partitionWorkerThreads")}
  ${extractFn("workerPreferenceKey")}
  ${extractFn("clearProjectWorkerPreference")}
  ${extractFn("resolveDesktopWorkerId")}
  ${extractFn("applyWsEventToProjectSnapshot")}
  return { prefs, state, desktopConversations, history, projectSnapshotCache, workerPreferenceKey, resolveDesktopWorkerId, applyWsEventToProjectSnapshot };
`;
const ctx = new Function(code)();
const coord = { id: "thr_coord", role: "coordinator", is_default: true, status: "idle", updated_at: "2026-11-25T10:00:00Z" };
const active1 = { id: "thr_act1", role: "worker", status: "done", updated_at: "2026-11-25T10:01:00Z" };
const active2 = { id: "thr_act2", role: "worker", status: "running", updated_at: "2026-11-25T10:02:00Z" };
const attn = {
  id: "thr_attn", role: "worker", status: "waiting_user", updated_at: "2026-11-25T10:00:30Z",
  pending_request: { id: "req_1", status: "open", owner: "user", kind: "clarification" },
};
const resolved1 = { id: "thr_res1", role: "worker", status: "resolved", updated_at: "2026-11-25T10:05:00Z" };

// 1) Saved active worker is restored and preference kept.
ctx.state.threads = [coord, active1, active2, resolved1];
ctx.prefs.set(ctx.workerPreferenceKey("proj_a"), "thr_act1");
assert.equal(ctx.resolveDesktopWorkerId("proj_a", { hashThread: null, refreshing: false, target: coord }), "thr_act1");
assert.equal(ctx.prefs.get(ctx.workerPreferenceKey("proj_a")), "thr_act1");

// 2) Saved resolved worker is skipped, cleared from prefs, and falls back to active worker (preferring needsUserInput).
ctx.state.threads = [coord, active1, active2, attn, resolved1];
ctx.prefs.set(ctx.workerPreferenceKey("proj_a"), "thr_res1");
assert.equal(ctx.resolveDesktopWorkerId("proj_a", { hashThread: null, refreshing: false, target: coord }), "thr_attn");
assert.equal(ctx.prefs.has(ctx.workerPreferenceKey("proj_a")), false);

// 3) Saved resolved worker without attention falls back to first active worker (by STATUS_RANK).
ctx.state.threads = [coord, active1, active2, resolved1];
ctx.prefs.set(ctx.workerPreferenceKey("proj_a"), "thr_res1");
assert.equal(ctx.resolveDesktopWorkerId("proj_a", { hashThread: null, refreshing: false, target: coord }), "thr_act2");
assert.equal(ctx.prefs.has(ctx.workerPreferenceKey("proj_a")), false);

// 4) Saved resolved worker when NO active workers exist returns null and clears stale pref.
ctx.state.threads = [coord, resolved1];
ctx.prefs.set(ctx.workerPreferenceKey("proj_a"), "thr_res1");
assert.equal(ctx.resolveDesktopWorkerId("proj_a", { hashThread: null, refreshing: false, target: coord }), null);
assert.equal(ctx.prefs.has(ctx.workerPreferenceKey("proj_a")), false);

// 5) Explicit hashThread still respects history.state.terraceWorkerId for the matching project.
ctx.history.state = { terraceProjectId: "proj_a", terraceWorkerId: "thr_res1" };
assert.equal(ctx.resolveDesktopWorkerId("proj_a", { hashThread: coord, refreshing: false, target: coord }), "thr_res1");
assert.equal(ctx.resolveDesktopWorkerId("proj_b", { hashThread: coord, refreshing: false, target: coord }), null);

// A captured history entry can precede a newer browser state or a partial summary.
ctx.state.threads = [coord, active1, resolved1];
assert.equal(ctx.resolveDesktopWorkerId("proj_a", { hashThread: coord, target: coord, historyWorkerId: active1.id }), active1.id);
assert.equal(ctx.resolveDesktopWorkerId("proj_a", { hashThread: coord, target: coord, historyWorkerId: "thr_missing" }), null);

// An explicit close suppresses the automatic worker, but history can still reopen its captured worker.
ctx.prefs.set(ctx.workerPreferenceKey("proj_a"), "");
assert.equal(ctx.resolveDesktopWorkerId("proj_a", { target: coord }), null);
assert.equal(ctx.resolveDesktopWorkerId("proj_a", { target: coord, historyWorkerId: active1.id }), active1.id);
assert.equal(ctx.resolveDesktopWorkerId("proj_b", { target: coord }), active1.id);

// 6) Narrow viewport or refreshing or non-coordinator target returns null.
ctx.desktopConversations.matches = false;
assert.equal(ctx.resolveDesktopWorkerId("proj_a", { hashThread: null, refreshing: false, target: coord }), null);
ctx.desktopConversations.matches = true;
assert.equal(ctx.resolveDesktopWorkerId("proj_a", { hashThread: null, refreshing: true, target: coord }), null);
assert.equal(ctx.resolveDesktopWorkerId("proj_a", { hashThread: null, refreshing: false, target: active1 }), null);

// 7) Out-of-order WS thread.updated (older updated_at) must NOT clear saved worker preference,
//    while a newer resolved event DOES clear it.
ctx.prefs.set(ctx.workerPreferenceKey("proj_a"), "thr_act1");
ctx.projectSnapshotCache.set("proj_a", {
  threads: [{ id: "thr_act1", role: "worker", status: "running", updated_at: "2026-11-25T10:10:00Z" }],
});
ctx.applyWsEventToProjectSnapshot("proj_a", "thread.updated", {
  thread: { id: "thr_act1", role: "worker", status: "resolved", updated_at: "2026-11-25T10:05:00Z" },
});
assert.equal(ctx.prefs.get(ctx.workerPreferenceKey("proj_a")), "thr_act1");
ctx.applyWsEventToProjectSnapshot("proj_a", "thread.updated", {
  thread: { id: "thr_act1", role: "worker", status: "resolved", updated_at: "2026-11-25T10:12:00Z" },
});
assert.equal(ctx.prefs.has(ctx.workerPreferenceKey("proj_a")), false);

console.log("RETURN_PROJECT_WORKER_RESOLUTION_OK");
"""
        res = subprocess.run(
            ["node", "-e", script, str(app_bundle_path())],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
        self.assertIn("RETURN_PROJECT_WORKER_RESOLUTION_OK", res.stdout)

    def test_live_work_trace_minimalist_labels_and_no_blinking_cursor(self):
        """Enforce Option 1 pure Codex minimalist labels, duration formatting, tool grouping, and zero blinking cursor."""
        css = frontend_source("css")
        js = frontend_source("js")
        self.assertNotIn("streaming-cursor", css)
        self.assertNotIn("streaming-cursor", js)
        self.assertNotIn("@keyframes blink", css)
        self.assertIn(".work-live-status", css)
        self.assertIn("@keyframes workTraceShimmer", css)
        self.assertIn("prefers-reduced-motion", css)

        script = r"""
const assert = require("assert");
const fs = require("fs");
const vm = require("vm");
const i18nSrc = fs.readFileSync(process.argv[1], "utf8");
const appSrc = fs.readFileSync(process.argv[2], "utf8");

const i18nWin = { localStorage: { getItem: () => null, setItem() {} }, navigator: { language: "en-US" } };
vm.runInNewContext(i18nSrc, {
  window: i18nWin,
  document: { documentElement: {}, querySelectorAll: () => [], getElementById: () => null },
  localStorage: i18nWin.localStorage,
  navigator: i18nWin.navigator,
});
const i18n = i18nWin.TerraceI18n;
const tr = (key, vars) => i18n.t(key, vars);

function extractFn(name) {
  const m = appSrc.match(new RegExp(`  function ${name}\\b[\\s\\S]*?\\n  \\}`, "m"));
  assert.ok(m, "missing function " + name);
  return m[0];
}
function extractConstBlock(name) {
  const start = appSrc.indexOf(`  const ${name} =`);
  assert.notEqual(start, -1, "missing const " + name);
  let i = start;
  let depth = 0;
  let seenBrace = false;
  let quote = "";
  for (; i < appSrc.length; i++) {
    const ch = appSrc[i];
    if (quote) {
      if (ch === "\\") { i++; continue; }
      if (ch === quote) quote = "";
      continue;
    }
    if (ch === '"' || ch === "'" || ch === "`") { quote = ch; continue; }
    if (ch === "{") { depth++; seenBrace = true; }
    else if (ch === "}") { depth--; }
    else if (ch === ";" && (!seenBrace || depth === 0)) {
      return appSrc.slice(start, i + 1);
    }
  }
  throw new Error("unterminated const " + name);
}

const fnsList = [
  "extractThreadIdFromToolOutput",
  "classifyWorkToolCategory",
  "formatWorkDuration",
  "formatElapsedSince",
  "summarizeToolCalls",
  "toolCallsCount",
  "hasWorkTrace",
  "workTracePhase",
  "desiredWorkTraceOpen",
  "isProgressOnly",
  "isPublicCommentary",
  "extractThinkingExcerptFromText",
  "extractThinkingExcerpt",
  "displayedThinkingExcerpt",
  "clearThinkingExcerpt",
  "formatLiveWorkStatus",
  "formatSettledWorkLabel",
  "summarizeToolGroup",
  "buildWorkTraceTimeline",
];
const code = [
  extractConstBlock("THREAD_ID_PATTERN"),
  extractConstBlock("THREAD_ID"),
  extractConstBlock("DISPATCH_TOOL_RE"),
  extractConstBlock("TOOL_TERMINAL_SVG"),
  extractConstBlock("TOOL_WEB_SVG"),
  extractConstBlock("TOOL_FILE_SVG"),
  extractConstBlock("TOOL_EDIT_SVG"),
  extractConstBlock("TOOL_SEARCH_SVG"),
  extractConstBlock("TOOL_WORKER_SVG"),
  extractConstBlock("TOOL_GENERIC_SVG"),
  extractConstBlock("WORK_TOOL_ICONS"),
  extractConstBlock("WORK_STATUS_KEYS"),
  extractConstBlock("WORK_ACTION_KEYS"),
  ...fnsList.map(extractFn),
  `module.exports = { ${fnsList.join(", ")} };`,
].join("\n\n");

const mod = { exports: {} };
const workTraceUserChoice = new Map();
vm.runInNewContext(code, { module: mod, tr, state: { threads: [] }, Date, workTraceUserChoice });
const fns = mod.exports;

const live = {id: "sample", status: "streaming", content: " \n", work_trace: [{kind: "thinking", text: "Plan"}]};
const reply = {...live, content: "Answer"};
assert.equal(fns.desiredWorkTraceOpen(live), false);
assert.equal(fns.desiredWorkTraceOpen({...live, wait_started_ms: 1}), false);
workTraceUserChoice.set(live.id, {phase: "working", open: false});
assert.equal(fns.desiredWorkTraceOpen(live), false);
workTraceUserChoice.set(live.id, {phase: "working", open: true});
assert.equal(fns.desiredWorkTraceOpen(live), true);
assert.equal(fns.desiredWorkTraceOpen(reply), false);
assert.equal(fns.desiredWorkTraceOpen(live), false);
assert.equal(fns.desiredWorkTraceOpen(reply), false);
for (const status of ["done", "error", "interrupted"]) {
  assert.equal(fns.desiredWorkTraceOpen({...live, status}), false);
}
workTraceUserChoice.set(live.id, {phase: "response", open: true});
assert.equal(fns.desiredWorkTraceOpen(reply), true);
assert.equal(fns.desiredWorkTraceOpen({...reply, status: "done"}), true);
workTraceUserChoice.set(live.id, {phase: "response", open: false});
assert.equal(fns.desiredWorkTraceOpen(reply, true), false);

// 1. Duration formatting (EN + ZH)
i18n.setLang("en");
assert.equal(fns.formatWorkDuration(0), "0s");
assert.equal(fns.formatWorkDuration(420), "<1s");
assert.equal(fns.formatWorkDuration(12000), "12s");
assert.equal(fns.formatWorkDuration(60000), "1m");
assert.equal(fns.formatWorkDuration(71000), "1m 11s");
assert.equal(fns.formatWorkDuration(3720000), "1h 2m");

i18n.setLang("zh");
assert.equal(fns.formatWorkDuration(0), "0 秒");
assert.equal(fns.formatWorkDuration(420), "<1 秒");
assert.equal(fns.formatWorkDuration(12000), "12 秒");
assert.equal(fns.formatWorkDuration(60000), "1 分");
assert.equal(fns.formatWorkDuration(71000), "1 分 11 秒");
assert.equal(fns.formatWorkDuration(3720000), "1 小时 2 分");

// 2. Option 1 pure minimalist collapsed labels (NO tool counts, explicit Stopped/Failed, quiet legacy fallback)
i18n.setLang("en");
const doneLabel = fns.formatSettledWorkLabel({ status: "done", worked_ms: 71000, tool_calls_count: 14 });
const segment = {role: "assistant", status: "done", content: "", worked_ms: 12000};
for (const kind of ["thinking", "tool", "internal"]) {
  const trace = [{kind, text: "Not a reply"}];
  assert.equal(fns.formatSettledWorkLabel({...segment, work_trace: trace}), "Activity · 12s");
}
assert.equal(fns.formatSettledWorkLabel({...segment, worked_ms: 0, tool_calls_count: 1}), "Activity");
assert.equal(fns.formatSettledWorkLabel({...segment, content: "Answer"}), "Worked for 12s");
assert.equal(doneLabel, "Worked for 1m 11s");
assert.equal(/\btool\b|14|cmd/i.test(doneLabel), false, "Must not include tool counts: " + doneLabel);
assert.equal(fns.formatSettledWorkLabel({ status: "done", worked_ms: 12000 }), "Worked for 12s");
assert.equal(fns.formatSettledWorkLabel({ status: "done", worked_ms: 0, tool_calls_count: 16 }), "Work trace");
assert.equal(fns.formatSettledWorkLabel({ status: "interrupted", worked_ms: 42000 }), "Worked for 42s");
assert.equal(fns.formatSettledWorkLabel({ status: "interrupted", worked_ms: 0 }), "Work trace");
assert.equal(fns.formatSettledWorkLabel({ status: "error", worked_ms: 18000 }), "Failed after 18s");
assert.equal(fns.formatSettledWorkLabel({ status: "error", worked_ms: 0 }), "Failed");

i18n.setLang("zh");
const doneLabelZh = fns.formatSettledWorkLabel({ status: "done", worked_ms: 71000, tool_calls_count: 14 });
assert.equal(doneLabelZh, "用时 1 分 11 秒");
assert.equal(/工具|14|命令/.test(doneLabelZh), false, "Must not include tool counts: " + doneLabelZh);
assert.equal(fns.formatSettledWorkLabel({ status: "done", worked_ms: 12000 }), "用时 12 秒");
assert.equal(fns.formatSettledWorkLabel({ status: "done", worked_ms: 0, tool_calls_count: 16 }), "工作过程");
assert.equal(fns.formatSettledWorkLabel({ status: "interrupted", worked_ms: 42000 }), "用时 42 秒");
assert.equal(fns.formatSettledWorkLabel({ status: "interrupted", worked_ms: 0 }), "工作过程");
assert.equal(fns.formatSettledWorkLabel({ status: "error", worked_ms: 18000 }), "失败 · 18 秒");
assert.equal(fns.formatSettledWorkLabel({ status: "error", worked_ms: 0 }), "失败");

const pure = {...reply, status: "done", worked_ms: 42000};
assert.equal(fns.formatSettledWorkLabel(pure), "思考了 42 秒");
assert.equal(fns.formatSettledWorkLabel({...pure, worked_ms: 0}), "思考过程");
i18n.setLang("en");
assert.equal(fns.formatSettledWorkLabel(pure), "Thought for 42s");
assert.equal(fns.formatSettledWorkLabel({...pure, worked_ms: 0}), "Thought");
for (const extra of [{tool_calls_count: 1}, {status: "interrupted"},
    ...["tool", "commentary"].map(kind => ({work_trace: [...pure.work_trace, {kind}]}))]) {
  assert.equal(fns.formatSettledWorkLabel({...pure, ...extra}), "Worked for 42s");
}

const excerpt = fns.extractThinkingExcerptFromText;
for (const text of [null, "", "  ", "Plan", "Okay, wait", "嗯，看看", "First, brief."]) {
  assert.equal(excerpt(text), "");
}
assert.equal(excerpt("# First topic\nMore details.\n**Refining Chinese woodworking terminology**\nNext"),
  "Refining Chinese woodworking terminology");
assert.equal(excerpt("**Earlier**\n#### **检查连接方式**：\nDetails."), "检查连接方式");
for (const fence of ["\x60\x60\x60", "~~~"]) {
  const code = fence + "python\n# Ignore this comment\n**Not a heading**";
  assert.equal(excerpt(code), "");
  assert.equal(excerpt("## Real heading\n" + code + "\n" + fence), "Real heading");
  assert.equal(excerpt(code + "\n" + fence + "\n## Next heading"), "Next heading");
}
assert.equal(excerpt("\x60\x60\x60foo\x60\x60\x60\n## Next heading"), "Next heading");
assert.equal(excerpt("**A** vs **B**"), "");
assert.equal(excerpt("## Real heading\n**First option** vs **Second option**"), "Real heading");
assert.equal(excerpt("检查配置文件参数。"), "检查配置文件参数");
assert.equal(excerpt("检查配置文件的参数。"), "检查配置文件的参数");
assert.equal(excerpt("检查配置文件中。"), "");
assert.equal(excerpt("- Compare files\n- Check dates\n> Verify names\n+ Read notes\n* Log\n1. Save."),
  "Compare files Check dates Verify names Read notes Log Save");
assert.equal(excerpt("An earlier paragraph.\n\nOkay, let me compare the [two options](https://example.org). Yes!"),
  "compare the two options");
assert.equal(excerpt("Wait, check *both* layouts; First, review \x60sample.md\x60 carefully. More"),
  "review sample.md carefully");
assert.equal(excerpt("Hmm, Comparing the two layouts, with"), "Comparing the two layouts, with");
assert.equal(excerpt("好的，让我先比较两种不同的拼接方式，接着"), "比较两种不同的拼接方式，接着");
assert.equal(excerpt("先找出两个版本之间的区别。嗯，再检查日期与记录是否一致。对！"), "再检查日期与记录是否一致");
assert.equal(excerpt("Review: two paths"), "");
assert.equal(excerpt("Review: both paths"), "Review: both paths");
assert.equal(excerpt("检查".repeat(40)), "检查".repeat(40));
assert.equal(excerpt("检查".repeat(41)), "检查".repeat(39) + "检…");
assert.equal(excerpt("Testing ".repeat(19) + "complete"), "Testing ".repeat(19) + "complete");
assert.equal(excerpt("Testing ".repeat(19) + "incomplete"), "Testing ".repeat(19).trim() + "…");
assert.equal(fns.extractThinkingExcerpt({thinking: "**Legacy heading**"}), "Legacy heading");
assert.equal(fns.extractThinkingExcerpt({thinking: "**Legacy heading**", work_trace: [
  {kind:"thinking",text:"**Original heading**"}, {kind:"thinking",text:"## Latest heading"},
  {kind:"commentary",text:"## Visible note"}]}), "Latest heading");

// 3. Live status & grouped tool rows (EN + ZH)
i18n.setLang("en");
assert.equal(fns.formatLiveWorkStatus({ status: "streaming", content: "" }), "Thinking");
assert.equal(fns.formatLiveWorkStatus({
  status: "streaming",
  tool_calls: [{ name: "run_command", status: "running", parameters: { CommandLine: "go test" } }],
}), "Running command");
assert.equal(fns.formatLiveWorkStatus({
  status: "streaming",
  work_trace: [{ kind: "thinking", text: "Planning edits" }],
}), "Thinking");
assert.equal(fns.formatLiveWorkStatus({
  status: "streaming",
  work_trace: [{ kind: "commentary", text: "Inspecting files" }],
  tool_calls: [{ name: "read_file", status: "done" }],
}), "Working");

const grp1 = fns.summarizeToolGroup([
  { tool_name: "run_command", call: { name: "run_command", status: "done" } },
  { tool_name: "web_search", call: { name: "web_search", status: "done" } },
]);
assert.equal(grp1.label, "Ran a command, searched the web");
assert.equal(grp1.running, false);

const grp2 = fns.summarizeToolGroup([
  { tool_name: "bash", call: { name: "bash", status: "done" } },
  { tool_name: "exec_command", call: { name: "exec_command", status: "done" } },
]);
assert.equal(grp2.label, "Ran commands");

const grpRun = fns.summarizeToolGroup([
  { tool_name: "read_file", call: { name: "read_file", status: "done" } },
  { tool_name: "edit_file", call: { name: "edit_file", status: "running" } },
]);
assert.equal(grpRun.label, "Read a file, editing a file");
assert.equal(grpRun.running, true);

i18n.setLang("zh");
assert.equal(fns.summarizeToolGroup([
  { tool_name: "run_command", call: { name: "run_command", status: "done" } },
  { tool_name: "web_search", call: { name: "web_search", status: "done" } },
]).label, "运行了命令、搜索了网页");
assert.equal(fns.summarizeToolGroup([
  { tool_name: "read_file", call: { name: "read_file", status: "done" } },
  { tool_name: "read_file", call: { name: "read_file", status: "done" } },
]).label, "读取了文件");

// 4. Chronological timeline interleaving & legacy fallback
i18n.setLang("en");
const tl = fns.buildWorkTraceTimeline({
  work_trace: [
    { kind: "thinking", id: "th1", text: "Need to verify CLI flags." },
    { kind: "commentary", id: "c1", text: "Checking local install and upstream docs." },
    { kind: "tool", tool_id: "t1", tool_name: "run_command" },
    { kind: "tool", tool_id: "t2", tool_name: "web_search" },
    { kind: "commentary", id: "c2", text: "Now running the remaining checks." },
    { kind: "tool", tool_id: "t3", tool_name: "bash" },
    { kind: "tool", tool_id: "t4", tool_name: "bash" },
  ],
  tool_calls: [
    { id: "t1", name: "run_command", status: "done" },
    { id: "t2", name: "web_search", status: "done" },
    { id: "t3", name: "bash", status: "done" },
    { id: "t4", name: "bash", status: "done" },
  ],
});
assert.deepEqual(tl.map((e) => e.kind), ["thinking", "commentary", "tool_group", "commentary", "tool_group"]);
assert.equal(tl[2].items.length, 2);
assert.equal(tl[4].items.length, 2);

const legacyTl = fns.buildWorkTraceTimeline({
  thinking: "Legacy reasoning",
  tool_calls_count: 16,
  tool_calls_omitted: true,
  tool_calls: [],
});
assert.deepEqual(legacyTl.map((e) => e.kind), ["thinking", "legacy_tools"]);
assert.equal(legacyTl[1].count, 16);
assert.equal(legacyTl[1].omitted, true);

assert.equal(fns.hasWorkTrace({ content: "Plain final answer", tool_calls: [], work_trace: [] }), false);
assert.equal(fns.hasWorkTrace({ work_trace: [{ kind: "commentary", text: "Checking..." }] }), true);
assert.equal(fns.hasWorkTrace({ tool_calls_count: 3, tool_calls: [] }), true);

console.log("LIVE_WORK_TRACE_LOGIC_OK");
"""
        res = subprocess.run(
            ["node", "-e", script, str(APP_ROOT / "static" / "i18n.js"), str(app_bundle_path())],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
        self.assertIn("LIVE_WORK_TRACE_LOGIC_OK", res.stdout)

    def test_live_status_indicator_fits_rotating_stars(self) -> None:
        css = frontend_source("css")
        live = css.split(".activity-fold.is-live > summary {", 1)[1].split("}", 1)[0]
        self.assertIn("font-size: calc(var(--fs-body) - 0.5px);", live)
        self.assertIn("color: var(--text-secondary);", live)
        for selector, size in ((".work-stars", 22), (".work-status-indicator", 22),
                               (".work-status-tool-ico svg.ico.work-tool-svg", 16)):
            rule = css.split(selector + " {", 1)[1].split("}", 1)[0]
            self.assertIn(f"width: {size}px;", rule)
            self.assertIn(f"height: {size}px;", rule)

    def test_live_status_capsule_orb_and_motion_contract(self) -> None:
        """Verify shared gooey orb filter, capsule CSS, phase/elapsed separation, quiet waiting, and reduced-motion."""
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        css = frontend_source("css")

        # Single shared SVG filter outside #coordinator-pane so dual-pane cloning never creates duplicate IDs.
        self.assertEqual(html.count('id="terrace-goo-orb"'), 1)
        self.assertLess(html.index('id="terrace-goo-orb"'), html.index('id="coordinator-pane"'))
        self.assertIn('id="terrace-goo-orb" filterUnits="userSpaceOnUse" x="0" y="0" width="24" height="24"', html)
        self.assertIn("feGaussianBlur", html)
        self.assertIn("feColorMatrix", html)
        self.assertIn('values="1 0 0 0 0  0 1 0 0 0  0 0 1 0 0  0 0 0 6 -2.5"', html)
        self.assertIn('<feComposite in="SourceGraphic" in2="goo" operator="atop" />', html)

        # Cohesive motion styles across live capsule, gooey orb, tool morph, reply reveal, dispatch row, and reduced-motion.
        for token in (
            ".terrace-svg-defs {",
            ".work-live-status.is-waiting {",
            ".activity-fold.is-live > summary {",
            ".work-status-indicator {",
            ".work-orb-goo {",
            "@keyframes workOrbDotA",
            "@keyframes workOrbDotB",
            "@keyframes workToolBreathe",
            "@keyframes workLabelReveal",
            "-webkit-mask-image: var(--reveal)",
            "mask-image: var(--reveal)",
            "@keyframes workLabelFade",
            "@keyframes workPulse",
            "@keyframes msg-bubble-reveal",
            ".coord-dispatch-working-label {",
        ):
            self.assertIn(token, css, f"Missing CSS rule: {token}")
        reduced = css.split("@media (prefers-reduced-motion: reduce) {", 1)[1]
        for token in (
            ".work-orb-goo {",
            "filter: none !important;",
            ".work-orb-dot-b {",
            "display: none !important;",
            ".work-live-status,",
            ".activity-fold.is-live > summary,",
            ".coord-dispatch-working-label",
            ".msg-bubble.msg-bubble-reveal",
        ):
            self.assertIn(token, reduced, f"Missing reduced-motion override: {token}")

        script = r"""
const assert = require("assert");
const fs = require("fs");
const vm = require("vm");
const i18nSrc = fs.readFileSync(process.argv[1], "utf8");
const appSrc = fs.readFileSync(process.argv[2], "utf8");

const i18nWin = { localStorage: { getItem: () => null, setItem() {} }, navigator: { language: "en-US" } };
vm.runInNewContext(i18nSrc, {
  window: i18nWin,
  document: { documentElement: {}, querySelectorAll: () => [], getElementById: () => null },
  localStorage: i18nWin.localStorage,
  navigator: i18nWin.navigator,
});
const i18n = i18nWin.TerraceI18n;
i18n.setLang("en");
const tr = (key, vars) => i18n.t(key, vars);
const escHtml = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

function extractFn(name) {
  const m = appSrc.match(new RegExp(`  function ${name}\\b[\\s\\S]*?\\n  \\}`, "m"));
  assert.ok(m, "missing function " + name);
  return m[0];
}
function extractConstBlock(name) {
  const start = appSrc.indexOf(`  const ${name} =`);
  assert.notEqual(start, -1, "missing const " + name);
  let i = start;
  let depth = 0;
  let seenBrace = false;
  let quote = "";
  for (; i < appSrc.length; i++) {
    const ch = appSrc[i];
    if (quote) {
      if (ch === "\\") { i++; continue; }
      if (ch === quote) quote = "";
      continue;
    }
    if (ch === '"' || ch === "'" || ch === "`") { quote = ch; continue; }
    if (ch === "{") { depth++; seenBrace = true; }
    else if (ch === "}") { depth--; }
    else if (ch === ";" && (!seenBrace || depth === 0)) {
      return appSrc.slice(start, i + 1);
    }
  }
  throw new Error("unterminated const " + name);
}

let reducedMotion = false;
const fakeWindow = { matchMedia: () => ({ matches: reducedMotion }) };
const fakeDocument = { hidden: false };
let fakeClockMs = 0;
let nextTimerId = 1;
const pendingTimers = new Map();
function fakeSetTimeout(fn, delay = 0) {
  const id = nextTimerId++;
  pendingTimers.set(id, { fn, runAt: fakeClockMs + Number(delay || 0) });
  return id;
}
function fakeClearTimeout(id) {
  pendingTimers.delete(id);
}
function advanceTimers(ms) {
  const target = fakeClockMs + ms;
  while (true) {
    let nextId = null;
    let nextEntry = null;
    for (const [id, entry] of pendingTimers.entries()) {
      if (entry.runAt <= target && (!nextEntry || entry.runAt < nextEntry.runAt)) {
        nextId = id;
        nextEntry = entry;
      }
    }
    if (!nextEntry) break;
    fakeClockMs = nextEntry.runAt;
    pendingTimers.delete(nextId);
    nextEntry.fn();
  }
  fakeClockMs = target;
}
let fakeNow = Date.parse("2026-12-16T10:00:04Z");
class FakeDate extends Date {
  constructor(...args) { super(...(args.length ? args : [fakeNow])); }
  static now() { return fakeNow; }
}

const fnsList = [
  "extractThreadIdFromToolOutput",
  "classifyWorkToolCategory",
  "formatWorkDuration",
  "activeStart",
  "formatElapsedSince",
  "summarizeToolCalls",
  "toolCallsCount",
  "extractThinkingExcerptFromText",
  "extractThinkingExcerpt",
  "displayedThinkingExcerpt",
  "clearThinkingExcerpt",
  "formatLiveWorkStatus",
  "isWorkReducedMotion",
  "resolveLiveWorkState",
  "renderLiveStatusIndicatorHtml",
  "renderLiveCapsuleInnerHtml",
  "applyLiveCapsuleMeta",
  "clearLiveCapsuleMeta",
  "cancelCapsuleWidthMorph",
  "animateCapsuleWidth",
  "triggerPhaseLabelReveal",
  "triggerToolIconSwap",
  "captureLiveCapsuleSnapshot",
  "animateLiveCapsuleHandoff",
  "syncLiveCapsuleElement",
  "prefersReducedMotion",
  "isPaneMotionVisible",
  "markBubbleReveal",
  "markCapsuleEnter",
];
const constsList = [
  "THREAD_ID_PATTERN",
  "THREAD_ID",
  "DISPATCH_TOOL_RE",
  "CHEVRON_SVG",
  "TOOL_TERMINAL_SVG",
  "TOOL_WEB_SVG",
  "TOOL_FILE_SVG",
  "TOOL_EDIT_SVG",
  "TOOL_SEARCH_SVG",
  "TOOL_WORKER_SVG",
  "TOOL_GENERIC_SVG",
  "WORK_TOOL_ICONS",
  "WORK_STATUS_KEYS",
  "WORK_ORB_SVG",
  "thinkingExcerpts",
];
const code = [
  ...constsList.map(extractConstBlock),
  ...fnsList.map(extractFn),
  `module.exports = { ${fnsList.join(", ")}, WORK_ORB_SVG };`,
].join("\n\n");

const mod = { exports: {} };
vm.runInNewContext(code, {
  module: mod,
  tr,
  escHtml,
  state: { threads: [] },
  Date: FakeDate,
  window: fakeWindow,
  document: fakeDocument,
  isPaneVisible: (pane) => !pane?.root?.hidden,
  setTimeout: fakeSetTimeout,
  clearTimeout: fakeClearTimeout,
});
const fns = mod.exports;

// 1. Orb SVG contains zero inline id= attributes (uses shared filter in index.html).
assert.equal(/\bid=/.test(fns.WORK_ORB_SVG), false, "Orb SVG must not embed duplicate IDs");

// 2. Dual-mode semantic resolution: Thinking/Working -> orb; running tool -> matching category.
const thinkingState = fns.resolveLiveWorkState({ status: "streaming", content: "" });
assert.deepEqual(thinkingState, { mode: "orb", category: "", label: "Thinking", phaseKey: "orb:Thinking" });

const workingState = fns.resolveLiveWorkState({
  status: "streaming",
  tool_calls: [{ id: "t1", name: "read_file", status: "done" }],
});
assert.equal(workingState.mode, "orb");
assert.equal(workingState.label, "Working");

for (const [toolName, wantCat, wantLabel] of [
  ["run_command", "command", "Running command"],
  ["web_search", "web", "Searching the web"],
  ["read_file", "read", "Reading files"],
  ["edit_file", "edit", "Editing files"],
  ["grep_search", "search", "Searching"],
  ["spawn_worker_thread", "worker", "Coordinating workers"],
  ["custom_tool", "tool", "Using tool"],
]) {
  const st = fns.resolveLiveWorkState({
    status: "streaming",
    tool_calls: [{ id: "t_run", name: toolName, status: "running" }],
  });
  assert.equal(st.mode, "tool", toolName);
  assert.equal(st.category, wantCat, toolName);
  assert.equal(st.label, wantLabel, toolName);
}

// 3. Minimal capsule DOM verifies phase transitions vs elapsed ticks & reduced-motion.
function makeClassList() {
  const set = new Set();
  const adds = [];
  return {
    add: (...cls) => { for (const c of cls) { set.add(c); adds.push(c); } },
    remove: (...cls) => { for (const c of cls) set.delete(c); },
    contains: (c) => set.has(c),
    _adds: adds,
  };
}
function makeCapsuleEl() {
  const indicator = {
    dataset: { mode: "orb", toolCat: "" },
    classList: makeClassList(),
    toolIco: { innerHTML: "", classList: makeClassList(), offsetWidth: 16, addEventListener() {}, removeEventListener() {} },
    querySelector(sel) { return sel === ".work-status-tool-ico" ? this.toolIco : null; },
  };
  const labelSlot = { classList: makeClassList(), offsetWidth: 80, addEventListener() {}, removeEventListener() {} };
  const labelEl = { textContent: "" };
  const elapsedEl = { textContent: "", dataset: { startedAt: "" } };
  let mountedLive = false;
  const widthWrites = [];
  const styleObj = {
    _width: "",
    transition: "",
    get width() { return this._width; },
    set width(v) { this._width = v; widthWrites.push(v); },
  };
  const el = {
    isConnected: true,
    dataset: {},
    classList: makeClassList(),
    style: styleObj,
    offsetWidth: 120,
    _html: "",
    get innerHTML() { return this._html; },
    set innerHTML(v) {
      this._html = v;
      mountedLive = v.includes("work-status-indicator");
      const mLabel = v.match(/class="work-trace-label(?:\s[^"]*)?">([^<]*)</);
      labelEl.textContent = mLabel ? mLabel[1] : "";
      const mElapsed = v.match(/class="work-trace-elapsed"[^>]*>([^<]*)</);
      elapsedEl.textContent = mElapsed ? mElapsed[1] : "";
      const mMode = v.match(/data-mode="([^"]*)"/);
      indicator.dataset.mode = mMode ? mMode[1] : "orb";
      const mCat = v.match(/data-tool-cat="([^"]*)"/);
      indicator.dataset.toolCat = mCat ? mCat[1] : "";
    },
    getBoundingClientRect() {
      const len = labelEl.textContent.length + elapsedEl.textContent.length;
      return { width: 64 + len * 7 };
    },
    querySelector(sel) {
      if (!mountedLive) return null;
      if (sel === ".work-status-indicator") return indicator;
      if (sel === ".work-trace-label") return labelEl;
      if (sel === ".work-trace-elapsed") return elapsedEl;
      if (sel === ".work-trace-label-slot") return labelSlot;
      return null;
    },
    addEventListener() {},
    removeEventListener() {},
    _indicator: indicator,
    _labelSlot: labelSlot,
    _labelEl: labelEl,
    _elapsedEl: elapsedEl,
    _widthWrites: widthWrites,
  };
  return el;
}

const carousel = makeCapsuleEl();
const show = (text, extra = {}) => fns.syncLiveCapsuleElement(carousel, {
  id: "carousel", status: "streaming", work_trace: [{kind: "thinking", text}], ...extra,
});
show("Okay");
assert.equal(carousel._labelEl.textContent, "Thinking");
show("Comparing possible layouts");
assert.equal(carousel._labelEl.textContent, "Comparing possible layouts");
show("Comparing possible layouts in the revised document.");
show("Wait,");
assert.equal(carousel._labelEl.textContent, "Comparing possible layouts");
show("## Check the first draft");
show("## Review the second draft");
fakeNow += 2599;
advanceTimers(2599);
assert.equal(carousel._labelEl.textContent, "Comparing possible layouts");
fakeNow++;
advanceTimers(1);
assert.equal(carousel._labelEl.textContent, "Review the second draft");
show("## Compare dates");
show("## Compare dates", {tool_calls: [{name:"read_file", status:"running"}]});
assert.equal(carousel._labelEl.textContent, "Reading files");
fakeNow += 3000;
advanceTimers(3000);
assert.equal(carousel._labelEl.textContent, "Reading files");
show("## Compare dates");
assert.equal(carousel._labelEl.textContent, "Compare dates");
show("## Next stage");
carousel.isConnected = false;
advanceTimers(3000);
assert.equal(carousel._labelEl.textContent, "Compare dates");
fakeNow = Date.parse("2026-12-16T10:00:04Z");

const phases = makeCapsuleEl();
const first = {kind: "thinking", text: "## Review the inputs"};
const tool = {kind: "tool", tool_id: "read"};
const second = {kind: "thinking", text: "## Compare the results"};
function phase(trace, extra = {}) {
  fns.syncLiveCapsuleElement(phases, {
    id: "phases", status: "streaming", thinking: first.text, work_trace: trace, ...extra,
  });
  return phases._labelEl.textContent;
}
const read = status => ({tool_calls: [{id: "read", name: "read_file", status}]});
assert.equal(phase([first]), "Review the inputs");
assert.equal(phase([first, tool], read("running")), "Reading files");
assert.equal(phase([first, tool], read("done")), "Working");
fakeNow += 200;
advanceTimers(200);
assert.equal(phase([first, tool, second], read("done")), "Compare the results");
assert.equal(phase([second, first]), "Compare the results");
assert.equal(phase([second, first, {kind: "commentary", text: "A note"}]), "Working");
fakeNow += 3000;
advanceTimers(3000);
assert.equal(phases._labelEl.textContent, "Working");
assert.equal(phase([]), "Review the inputs");
assert.equal(phase([first], {content: "Reply started"}), "Working");
assert.equal(phase([second]), "Compare the results");
fakeNow = Date.parse("2026-12-16T10:00:04Z");

const el = makeCapsuleEl();
const startedIso = "2026-12-16T10:00:00Z";
fns.syncLiveCapsuleElement(el, { status: "streaming", created_at: startedIso, content: "" });
assert.equal(el.dataset.indicatorMode, "orb");
assert.equal(el._labelEl.textContent, "Thinking");
assert.equal(el._elapsedEl.textContent, "4s");
assert.match(
  el.innerHTML,
  /<span class="work-trace-elapsed"[^>]*\baria-hidden="true"/,
  "Elapsed counter inside aria-live capsule must be aria-hidden to avoid 1s screen-reader spam"
);

// Elapsed tick (4s -> 5s) with SAME phase must NOT trigger label reveal or width morph.
el._labelSlot.classList._adds.length = 0;
el._widthWrites.length = 0;
fakeNow = Date.parse("2026-12-16T10:00:05Z");
fns.syncLiveCapsuleElement(el, { status: "streaming", created_at: startedIso, content: "" });
assert.equal(el._elapsedEl.textContent, "5s");
assert.equal(el._labelSlot.classList._adds.length, 0, "Elapsed tick must not re-trigger phase reveal");
assert.equal(el._widthWrites.length, 0, "Elapsed tick must not re-trigger width morph");

// Phase change (Thinking orb -> Coordinating workers tool) MUST morph width and reveal label.
fns.syncLiveCapsuleElement(el, {
  status: "streaming",
  created_at: startedIso,
  tool_calls: [{ id: "w1", name: "spawn_worker_thread", status: "running" }],
});
assert.equal(el.dataset.indicatorMode, "tool");
assert.equal(el.dataset.toolCategory, "worker");
assert.equal(el._indicator.dataset.mode, "tool");
assert.ok(el._indicator.toolIco.innerHTML.includes("<svg "), "Tool SVG must be injected");
assert.equal(el._labelEl.textContent, "Coordinating workers");
assert.ok(el._labelSlot.classList._adds.includes("is-phase-entering"), "Phase change must trigger label reveal");
assert.ok(el._widthWrites.some((w) => w.endsWith("px")), "Phase change must animate width");
assert.ok(el.classList.contains("is-morphing"));
assert.ok(el.style.width.endsWith("px"));

// Fallback 380ms timer cleans up .is-morphing and inline width if transitionend never fires (e.g. hidden tab).
advanceTimers(379);
assert.equal(el.classList.contains("is-morphing"), true, "Morph must remain active before 380ms fallback");
assert.ok(el.style.width.endsWith("px"), "Inline width must stay set before 380ms fallback");
advanceTimers(1);
assert.equal(el.classList.contains("is-morphing"), false, "380ms fallback must clear .is-morphing");
assert.equal(el.style.width, "", "380ms fallback must clear inline style.width");
assert.equal(el.style.transition, "", "380ms fallback must clear inline style.transition");

// Re-trigger morph so the wait-state assertion below also verifies active morph cancellation.
fns.syncLiveCapsuleElement(el, { status: "streaming", created_at: startedIso, content: "" });
assert.equal(el.classList.contains("is-morphing"), true);

// Wait state cancels morph, sets quiet is-waiting, omits shimmer/elapsed/indicator.
fns.syncLiveCapsuleElement(el, { status: "streaming", created_at: startedIso, wait_started_ms: 123456 });
assert.equal(el.classList.contains("is-waiting"), true);
assert.equal(el.classList.contains("is-morphing"), false);
assert.equal(el.dataset.livePhase, undefined);
assert.equal(el.innerHTML.includes("work-status-indicator"), false);
assert.equal(el.innerHTML.includes("work-trace-shimmer"), false);
assert.equal(el.innerHTML.includes("work-trace-elapsed"), false);

// Full-rebuild handoff with unchanged semantic phase/mode (e.g. 9s -> 10s width bump) must NOT morph width.
fakeNow = Date.parse("2026-12-16T10:00:09Z");
const beforeRebuild = makeCapsuleEl();
beforeRebuild.isConnected = false;
fns.syncLiveCapsuleElement(beforeRebuild, {
  status: "streaming",
  created_at: startedIso,
  tool_calls: [{ id: "r1", name: "read_file", status: "done" }],
});
beforeRebuild.isConnected = true;
const snap9s = fns.captureLiveCapsuleSnapshot(beforeRebuild);
assert.equal(snap9s.phaseKey, "orb:Working");
fakeNow = Date.parse("2026-12-16T10:00:10Z");
const rebuiltSamePhase = makeCapsuleEl();
rebuiltSamePhase.isConnected = false;
fns.syncLiveCapsuleElement(rebuiltSamePhase, {
  status: "streaming",
  created_at: startedIso,
  tool_calls: [{ id: "r1", name: "read_file", status: "done" }],
});
rebuiltSamePhase.isConnected = true;
assert.notEqual(rebuiltSamePhase.getBoundingClientRect().width, snap9s.width, "9s -> 10s must widen capsule");
rebuiltSamePhase._widthWrites.length = 0;
rebuiltSamePhase._labelSlot.classList._adds.length = 0;
fns.animateLiveCapsuleHandoff(rebuiltSamePhase, snap9s);
assert.equal(rebuiltSamePhase._widthWrites.length, 0, "Same-phase handoff must not animate width on 9s -> 10s");
assert.equal(rebuiltSamePhase.classList.contains("is-morphing"), false);
assert.equal(rebuiltSamePhase._labelSlot.classList._adds.length, 0);

// Full-rebuild handoff WITH a semantic phase/mode change MUST animate width and reveal label.
const rebuiltNewPhase = makeCapsuleEl();
rebuiltNewPhase.isConnected = false;
fns.syncLiveCapsuleElement(rebuiltNewPhase, {
  status: "streaming",
  created_at: startedIso,
  tool_calls: [{ id: "s2", name: "grep_search", status: "running" }],
});
rebuiltNewPhase.isConnected = true;
rebuiltNewPhase._widthWrites.length = 0;
rebuiltNewPhase._labelSlot.classList._adds.length = 0;
fns.animateLiveCapsuleHandoff(rebuiltNewPhase, snap9s);
assert.ok(rebuiltNewPhase._widthWrites.some((w) => w.endsWith("px")), "Changed-phase handoff must animate width");
assert.equal(rebuiltNewPhase.classList.contains("is-morphing"), true);
assert.ok(rebuiltNewPhase._labelSlot.classList._adds.includes("is-phase-entering"));
advanceTimers(380);
assert.equal(rebuiltNewPhase.classList.contains("is-morphing"), false);
assert.equal(rebuiltNewPhase.style.width, "");

// Hidden pane or hidden document skips bubble reveal & capsule enter consistently.
const makeAnimNode = () => ({ classList: makeClassList(), addEventListener() {} });
const hiddenPane = { root: { hidden: true } };
const visiblePane = { root: { hidden: false } };
const hiddenBubble = makeAnimNode();
fns.markBubbleReveal(hiddenBubble, hiddenPane);
assert.equal(hiddenBubble.classList.contains("msg-bubble-reveal"), false, "Hidden pane must skip bubble reveal");
const hiddenCapsule = makeAnimNode();
fns.markCapsuleEnter(hiddenCapsule, hiddenPane);
assert.equal(hiddenCapsule.classList.contains("work-capsule-enter"), false, "Hidden pane must skip capsule enter");
fakeDocument.hidden = true;
const bgBubble = makeAnimNode();
fns.markBubbleReveal(bgBubble, visiblePane);
assert.equal(bgBubble.classList.contains("msg-bubble-reveal"), false, "Hidden document must skip bubble reveal");
fakeDocument.hidden = false;
const liveBubble = makeAnimNode();
fns.markBubbleReveal(liveBubble, visiblePane);
assert.equal(liveBubble.classList.contains("msg-bubble-reveal"), true, "Visible pane must apply bubble reveal");
advanceTimers(360);
assert.equal(liveBubble.classList.contains("msg-bubble-reveal"), false, "Fallback timer clears bubble reveal");

// Reduced motion skips width morph and phase reveal on phase change.
reducedMotion = true;
fns.syncLiveCapsuleElement(el, { status: "streaming", created_at: startedIso, content: "" });
el._labelSlot.classList._adds.length = 0;
el._widthWrites.length = 0;
fns.syncLiveCapsuleElement(el, {
  status: "streaming",
  created_at: startedIso,
  tool_calls: [{ id: "s1", name: "grep_search", status: "running" }],
});
assert.equal(el.dataset.indicatorMode, "tool");
assert.equal(el._labelEl.textContent, "Searching");
assert.equal(el._labelSlot.classList._adds.length, 0, "Reduced motion must skip phase reveal");
assert.equal(el._widthWrites.some((w) => w.endsWith("px")), false, "Reduced motion must skip width morph");

console.log("LIVE_STATUS_CAPSULE_MOTION_OK");
"""
        res = subprocess.run(
            ["node", "-e", script, str(APP_ROOT / "static" / "i18n.js"), str(app_bundle_path())],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
        self.assertIn("LIVE_STATUS_CAPSULE_MOTION_OK", res.stdout)

    def test_cardless_approval_banner_markup_css_and_i18n(self) -> None:
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        css = frontend_source("css")
        i18n_src = (APP_ROOT / "static" / "i18n.js").read_text(encoding="utf-8")
        banner = html.split('id="attention-banner"', 1)[1].split("</section>", 1)[0]
        self.assertIn('id="attention-legacy"', banner)
        self.assertNotIn('id="attention-approve"', banner)
        self.assertNotIn('data-i18n="approval.approve"', banner)
        self.assertNotIn('id="attention-deny"', banner)
        self.assertNotIn('data-i18n="approval.deny"', banner)
        self.assertIn('id="attention-reply"', banner)
        self.assertIn('data-i18n="attention.replyAction"', banner)
        self.assertIn('id="attention-jump"', banner)
        self.assertIn('id="attention-dismiss"', banner)
        self.assertIn('data-i18n="attention.dismissAction"', banner)
        self.assertNotIn(">×<", banner)
        self.assertIn('id="attention-more"', banner)
        self.assertIn('aria-controls="attention-question"', banner)
        for selector in (".attention-legacy-content", ".attention-question", ".attention-actions", ".attention-dismiss", ".queue-blocked-hint", ".queue-action:disabled",
                         ".attention-question.expanded", ".attention-more", "::highlight(terrace-ask)"):
            self.assertIn(selector, css)
        for needle in (
            '"attention.replyAction": "Reply"',
            '"attention.replyAction": "回复"',
            '"attention.dismissAction": "Dismiss"',
            '"attention.dismissAction": "忽略"',
            '"attention.questionUnavailable":',
            '"attention.showMore": "Show more"',
            '"attention.showMore": "展开"',
            '"attention.showLess": "Show less"',
            '"attention.showLess": "收起"',
            '"queue.blockedByRequest": "Paused — answer or dismiss above"',
            '"queue.blockedByRequest": "等待处理上方请求"',
            '"queue.blockedByRequestTitle":',
        ):
            self.assertIn(needle, i18n_src)

    def test_boot_loading_state_markup_css_i18n_and_logic(self) -> None:
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        css = frontend_source("css")
        js = frontend_source("js")
        i18n_src = (APP_ROOT / "static" / "i18n.js").read_text(encoding="utf-8")

        # Raw HTML hides #empty-state before JS runs and shows #boot-loading-state instead.
        self.assertIn('<section id="empty-state" class="empty-state hidden">', html)
        self.assertRegex(
            html,
            r'<section id="boot-loading-state" class="boot-loading-state"[^>]*data-boot-state="loading">',
        )
        boot_section = html.split('id="boot-loading-state"', 1)[1].split("</section>", 1)[0]
        self.assertNotIn('class="boot-loading-state hidden"', html)
        self.assertIn('id="boot-loading-title"', boot_section)
        self.assertIn('data-i18n="boot.loading"', boot_section)
        self.assertIn('id="boot-loading-detail"', boot_section)
        self.assertIn('id="btn-boot-retry"', boot_section)
        self.assertIn('data-i18n="boot.retry"', boot_section)
        self.assertIn('<span id="project-switcher-name" data-i18n="boot.loadingShort">Loading…</span>', html)
        self.assertIn('<h1 id="active-thread-title" class="chat-title" data-i18n="boot.loadingShort">Loading…</h1>', html)
        self.assertIn('worker.querySelector("#boot-loading-state")?.remove();', js)

        for selector in (
            ".boot-loading-state {",
            ".boot-loading-card {",
            ".boot-loading-spinner {",
            '.boot-loading-state[data-boot-state="error"]',
        ):
            self.assertIn(selector, css)

        for needle in (
            '"boot.loading": "Loading workspace…"',
            '"boot.loading": "正在加载工作区…"',
            '"boot.loadingShort": "Loading…"',
            '"boot.loadingShort": "加载中…"',
            '"boot.loadFailed": "Could not load workspace"',
            '"boot.loadFailed": "无法加载工作区"',
            '"boot.loadFailedShort": "Failed to load"',
            '"boot.loadFailedShort": "加载失败"',
            '"boot.retry": "Retry"',
            '"boot.retry": "重试"',
        ):
            self.assertIn(needle, i18n_src)

        script = r"""
const fs = require("fs");
const vm = require("vm");
const assert = require("assert");

const i18n = require(process.argv[1]);
const appSrc = fs.readFileSync(process.argv[2], "utf8");
const tr = (k, v) => i18n.t(k, v);

function extractFn(name) {
  const marker = `\n  function ${name}(`;
  const start = appSrc.indexOf(marker);
  if (start < 0) throw new Error("Missing function " + name);
  const fnStart = start + 3;
  let i = fnStart + `function ${name}(`.length;
  let parenDepth = 1;
  let quote = "";
  let escaped = false;
  for (; i < appSrc.length && parenDepth > 0; i++) {
    const ch = appSrc[i];
    if (quote) {
      if (escaped) escaped = false;
      else if (ch === "\\") escaped = true;
      else if (ch === quote) quote = "";
      continue;
    }
    if (ch === "'" || ch === '"' || ch === "`") { quote = ch; continue; }
    if (ch === "(") parenDepth++;
    else if (ch === ")") parenDepth--;
  }
  const bodyOpen = appSrc.indexOf("{", i);
  if (bodyOpen < 0) throw new Error("Missing function body for " + name);
  i = bodyOpen + 1;
  let depth = 1;
  for (; i < appSrc.length && depth > 0; i++) {
    const ch = appSrc[i];
    if (quote) {
      if (escaped) escaped = false;
      else if (ch === "\\") escaped = true;
      else if (ch === quote) quote = "";
      continue;
    }
    if (ch === "'" || ch === '"' || ch === "`") { quote = ch; continue; }
    if (ch === "{") depth++;
    else if (ch === "}") depth--;
  }
  return appSrc.slice(fnStart, i);
}

const code = [
  extractFn("resolveEmptyPaneView"),
  extractFn("resolveProjectSwitcherState"),
  "module.exports = { resolveEmptyPaneView, resolveProjectSwitcherState };",
].join("\n\n");

const mod = { exports: {} };
vm.runInNewContext(code, { module: mod, tr });
const { resolveEmptyPaneView, resolveProjectSwitcherState } = mod.exports;

// Loading vs error vs truly empty vs active chat (including cached fast path)
assert.equal(resolveEmptyPaneView("loading", 0, false, false), "loading");
assert.equal(resolveEmptyPaneView("loading", 2, false, false), "loading");
assert.equal(resolveEmptyPaneView("loading", 0, true, true), "chat");
assert.equal(resolveEmptyPaneView("error", 0, false, false), "error");
assert.equal(resolveEmptyPaneView("error", 2, false, false), "error");
assert.equal(resolveEmptyPaneView("ready", 2, false, false), "loading");
assert.equal(resolveEmptyPaneView("ready", 0, false, false), "empty");
assert.equal(resolveEmptyPaneView("ready", 1, true, true), "chat");

i18n.setLang("en");
assert.deepEqual(resolveProjectSwitcherState("loading", null), { key: "boot.loadingShort", text: "Loading…" });
assert.deepEqual(resolveProjectSwitcherState("error", null), { key: "boot.loadFailedShort", text: "Failed to load" });
assert.deepEqual(resolveProjectSwitcherState("ready", null), { key: "project.noneYet", text: "No projects yet" });
assert.deepEqual(resolveProjectSwitcherState("ready", { name: "Alpha" }), { key: null, text: "Alpha" });

i18n.setLang("zh");
assert.deepEqual(resolveProjectSwitcherState("loading", null), { key: "boot.loadingShort", text: "加载中…" });
assert.deepEqual(resolveProjectSwitcherState("error", null), { key: "boot.loadFailedShort", text: "加载失败" });
assert.deepEqual(resolveProjectSwitcherState("ready", null), { key: "project.noneYet", text: "暂无项目" });

console.log("BOOT_LOADING_LOGIC_OK");
"""
        res = subprocess.run(
            ["node", "-e", script, str(APP_ROOT / "static" / "i18n.js"), str(app_bundle_path())],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
        self.assertIn("BOOT_LOADING_LOGIC_OK", res.stdout)

    def test_send_current_message_renders_and_reconciles_normal_and_steer_without_duplicates(self) -> None:
        self.run_frontend_node(r"""
function makeEl(tag = "div") {
  const classes = new Set();
  const attrs = new Map();
  const el = {
    tagName: tag.toUpperCase(),
    value: "",
    innerHTML: "",
    textContent: "",
    title: "",
    disabled: false,
    hidden: false,
    scrollTop: 0,
    scrollHeight: 100,
    clientHeight: 100,
    offsetWidth: 400,
    style: { setProperty() {}, removeProperty() {}, height: "", overflowY: "" },
    dataset: {},
    children: [],
    classList: {
      add(...xs) { xs.forEach((x) => classes.add(x)); },
      remove(...xs) { xs.forEach((x) => classes.delete(x)); },
      toggle(x, force) {
        if (force === undefined) {
          if (classes.has(x)) { classes.delete(x); return false; }
          classes.add(x); return true;
        }
        if (force) classes.add(x); else classes.delete(x);
        return Boolean(force);
      },
      contains(x) { return classes.has(x); },
    },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.get(k) ?? null; },
    removeAttribute(k) { attrs.delete(k); },
    appendChild(child) { el.children.push(child); return child; },
    insertBefore(child, ref) {
      const idx = el.children.indexOf(child);
      if (idx >= 0) el.children.splice(idx, 1);
      const refIdx = ref ? el.children.indexOf(ref) : -1;
      if (refIdx >= 0) el.children.splice(refIdx, 0, child);
      else el.children.push(child);
      return child;
    },
    append(...xs) { el.children.push(...xs); },
    prepend(...xs) { el.children.unshift(...xs); },
    remove() {},
    replaceChildren(...xs) { el.children = xs; },
    querySelector: (sel) => (sel?.startsWith(".runtime-picker-") || sel?.startsWith(".effort-picker-") ? makeEl("span") : null),
    querySelectorAll: () => [],
    contains: () => false,
    closest: () => null,
    focus() {},
    scrollTo() {},
    addEventListener() {},
    getBoundingClientRect: () => ({ top: 0, bottom: 100, left: 0, right: 400, width: 400, height: 100 }),
  };
  return el;
}

const byId = new Map();
const getEl = (id) => {
  if (!byId.has(id)) byId.set(id, makeEl());
  return byId.get(id);
};
sandbox.document.getElementById = getEl;
sandbox.document.createElement = (tag) => makeEl(tag);
sandbox.document.createDocumentFragment = () => makeEl("fragment");
sandbox.document.hidden = false;
sandbox.document.visibilityState = "visible";
sandbox.window.localStorage = { getItem: () => null, setItem() {}, removeItem() {} };
sandbox.localStorage = sandbox.window.localStorage;
sandbox.window.matchMedia = () => ({ matches: false });
sandbox.requestAnimationFrame = (cb) => cb();
sandbox.getComputedStyle = () => ({
  lineHeight: "20px",
  paddingTop: "8px",
  paddingBottom: "8px",
  borderTopWidth: "0px",
  borderBottomWidth: "0px",
  maxHeight: "200px",
});
sandbox.window.__terraceWsTiming = { pingIntervalMs: 5000, pongTimeoutMs: 5000, postSendSyncMs: 5000 };

const paneEls = new Map();
const paneEl = (id) => {
  if (!paneEls.has(id)) paneEls.set(id, makeEl());
  return paneEls.get(id);
};
paneEl("channel-view").append(makeEl("button"), makeEl("button"));
paneEl("composer-preview").classList.add("hidden");
paneEl("composer-slash-menu").classList.add("hidden");
paneEl("composer-wrap").classList.remove("hidden");

const thread = {
  id: "thr_live",
  project_id: "proj_1",
  role: "coordinator",
  status: "idle",
  driver: "claude",
  model: "sonnet",
  last_read_message_id: "msg_0",
  unread_count: 0,
};
state.user = "Alex";
state.activeProjectId = "proj_1";
state.activeProject = { id: "proj_1", coordinator_running_mode: "steer" };
state.projects = [state.activeProject];
state.threads = [thread];
state.messagesByThread[thread.id] = [
  { id: "msg_0", thread_id: thread.id, role: "assistant", content: "Ready", status: "done" },
];
state.queueByThread[thread.id] = [];

const pane = {
  name: "coordinator",
  root: makeEl("section"),
  activeThreadId: thread.id,
  elements: new Map(),
  el: paneEl,
  stickToBottom: true,
  lastMessageScrollTop: 0,
  messageScrollInputUntil: 0,
  selectSeq: 0,
  readVisit: { ready: true },
  pendingMessageSend: null,
  lastRenderedSignature: "",
  scrollByThread: new Map(),
};
conversationPanes.coordinator = pane;
conversationPanes.worker = {
  name: "worker",
  root: makeEl("section"),
  activeThreadId: null,
  elements: new Map(),
  el: () => makeEl(),
  stickToBottom: true,
  lastMessageScrollTop: 0,
  messageScrollInputUntil: 0,
  selectSeq: 0,
  readVisit: { ready: false },
  pendingMessageSend: null,
  lastRenderedSignature: "",
  scrollByThread: new Map(),
};

const pings = [];
sandbox.WebSocket = { OPEN: 1, CLOSING: 2, CLOSED: 3, CONNECTING: 0 };
state.ws = { readyState: 1, send(v) { pings.push(v); }, close() {} };
state.lastWsEpoch = "ep_1";
state.lastWsSeq = 10;
state.wsLastMessageAt = Date.now();

(async () => {
  // 1. Normal send (without reply target): renders optimistically immediately, reconciles on HTTP user_message,
  //    and does NOT duplicate when WS message.created arrives afterward.
  let fetchHandler = null;
  const fetchCalls = [];
  sandbox.fetch = async (url, opts = {}) => {
    fetchCalls.push({ url, method: opts.method || "GET", body: opts.body });
    return fetchHandler(url, opts);
  };

  let resolvePost;
  fetchHandler = () => new Promise((resolve) => {
    resolvePost = () => resolve({
      ok: true,
      status: 200,
      json: async () => ({
        ok: true,
        action: "started",
        user_message_id: "msg_u1",
        user_message: { id: "msg_u1", thread_id: thread.id, role: "user", content: "draft", status: "done" },
        assistant_message: { id: "msg_a1", thread_id: thread.id, role: "assistant", content: "", status: "streaming" },
        queue: [],
      }),
    });
  });

  setComposerInputValue(paneEl("composer-input"), "draft");
  const sendP = sendCurrentMessage(pane, "auto");
  // Immediately visible optimistically BEFORE HTTP resolves!
  let msgs = state.messagesByThread[thread.id];
  assert.equal(msgs.length, 2);
  assert.equal(msgs[1]._optimistic, true);
  assert.equal(msgs[1].content, "draft");
  assert.equal(getComposerInputValue(paneEl("composer-input")), "");
  assert.equal(state.draftsByThread[thread.id], "");

  resolvePost();
  assert.equal(await sendP, true);
  clearPostSendSync(thread.id);
  msgs = state.messagesByThread[thread.id];
  assert.equal(msgs.filter((m) => m.role === "user" && m.content === "draft").length, 1);
  assert.equal(msgs[1].id, "msg_u1");
  assert.equal(Boolean(msgs[1]._optimistic), false);
  assert.equal(msgs[2].id, "msg_a1");
  assert.equal(msgs[2].status, "streaming");

  // Duplicate WS message.created must reconcile in-place with zero duplicates.
  reconcileServerMessage(thread.id, { id: "msg_u1", thread_id: thread.id, role: "user", content: "draft", status: "done" });
  assert.equal(state.messagesByThread[thread.id].filter((m) => m.id === "msg_u1").length, 1);

  // 2. Steer send while running (async steer_item without synchronous user_message):
  //    stays visible immediately after HTTP 200, reconciles cleanly when WS message.created delivers queue_ids!
  thread.status = "running";
  fetchHandler = async () => ({
    ok: true,
    status: 200,
    json: async () => ({
      ok: true,
      action: "steered",
      steer_item: { id: "q_steer_1", content: "发布检查清单进展如何？", mode: "steer" },
      queue: [],
    }),
  });
  setComposerInputValue(paneEl("composer-input"), "发布检查清单进展如何？");
  assert.equal(await sendCurrentMessage(pane, "steer"), true);
  clearPostSendSync(thread.id);
  msgs = state.messagesByThread[thread.id];
  const steeredOpt = msgs.find((m) => m.role === "user" && m.content === "发布检查清单进展如何？");
  assert.ok(steeredOpt, "steered user message must remain visible after HTTP 200");
  assert.equal(steeredOpt._optimistic, true);
  assert.equal(steeredOpt._steerQueueId, "q_steer_1");

  // Reconcile via WS message.created carrying queue_ids.
  reconcileServerMessage(
    thread.id,
    { id: "msg_u2", thread_id: thread.id, role: "user", content: "发布检查清单进展如何？", status: "done" },
    { queueIds: ["q_steer_1"] }
  );
  msgs = state.messagesByThread[thread.id];
  assert.equal(msgs.filter((m) => m.role === "user" && m.content === "发布检查清单进展如何？").length, 1);
  assert.equal(msgs.find((m) => m.id === "msg_u2")._optimistic, undefined);

  assert.equal(getEl("toast-container").children.length, 0, "direct steer should be silent");

  const queuedSteer = { id: "q_steer_2", content: "Queued follow-up" };
  state.queueByThread[thread.id] = [queuedSteer];
  fetchHandler = async () => ({
    ok: true,
    status: 200,
    json: async () => ({ action: "steered", steer_item: queuedSteer, queue: [] }),
  });
  await actOnQueue(pane, "steer", queuedSteer.id);
  clearPostSendSync(thread.id);
  assert.equal(state.queueByThread[thread.id].length, 0);
  assert.equal(getEl("toast-container").children.length, 0, "queue steer should be silent");

  // 3. HTTP error rolls back optimistic message cleanly.
  thread.status = "idle";
  state.messagesByThread[thread.id].find(m => m.id === "msg_a1").status = "done";
  fetchHandler = async () => ({
    ok: false,
    status: 500,
    text: async () => JSON.stringify({ detail: "boom" }),
  });
  setComposerInputValue(paneEl("composer-input"), "should rollback");
  assert.equal(await sendCurrentMessage(pane, "auto"), false);
  assert.equal(state.messagesByThread[thread.id].some((m) => m.content === "should rollback"), false);
  assert.equal(getComposerInputValue(paneEl("composer-input")), "should rollback");

  // Sending separate review notes must leave the chat draft alone.
  assert.equal(await sendCurrentMessage(pane, "auto", "Review note"), false);
  assert.equal(getComposerInputValue(paneEl("composer-input")), "should rollback");
  assert.equal(state.draftsByThread[thread.id], "should rollback");

  // Quick replies keep a separate quote, even with a draft attachment and a failed send.
  const draftQuote = { message_id: "msg_a1", excerpt: "Finished old reply" };
  const draftFiles = [{ id: "map.png" }];
  state.replyTargets[thread.id] = draftQuote;
  state.attachmentsByThread[thread.id] = draftFiles;
  const answer = state.messagesByThread[thread.id][0];
  const target = { message_id: answer.id, excerpt: "  Trail\n  " + "x".repeat(300), block_index: 0 };
  thread.status = "running";
  for (const mode of ["steer", "queue"]) {
    thread.channel_running_mode = mode;
    const sending = win.helpers.sendQuickReply(pane, answer, target);
    const body = JSON.parse(fetchCalls.at(-1).body);
    assert.equal(body.mode, mode);
    assert.deepEqual(body.reply_to, { message_id: answer.id, excerpt: "Trail " + "x".repeat(233) + "…", block_index: 0 });
    assert.deepEqual(body.attachment_ids, []);
    assert.equal(await sending, false);
    assert.equal(state.replyTargets[thread.id], draftQuote);
    assert.equal(state.attachmentsByThread[thread.id], draftFiles);
    assert.equal(getComposerInputValue(paneEl("composer-input")), "should rollback");
  }
  delete thread.channel_running_mode;
  thread.status = "idle";
  delete state.replyTargets[thread.id];
  delete state.attachmentsByThread[thread.id];

  // A lost response after the WS echo must not bring a delivered draft back.
  let loseResponse;
  fetchHandler = () => new Promise((_, reject) => { loseResponse = reject; });
  setComposerInputValue(paneEl("composer-input"), "received before disconnect");
  const lost = sendCurrentMessage(pane, "auto");
  reconcileServerMessage(thread.id, {
    id: "msg_accepted", role: "user", content: "received before disconnect", status: "done",
  });
  loseResponse(new Error("Connection closed"));
  assert.equal(await lost, true);
  assert.equal(getComposerInputValue(paneEl("composer-input")), "");

  // A new server row dequeued from an older, identical queue item belongs to that older send.
  state.queueByThread[thread.id] = [{ id: "old_q", content: "same prompt" }];
  setComposerInputValue(paneEl("composer-input"), "same prompt");
  const repeated = sendCurrentMessage(pane, "queue");
  state.queueByThread[thread.id] = [];
  reconcileServerMessage(thread.id, { id: "old_q_msg", role: "user", content: "same prompt" }, { queueIds: ["old_q"] });
  loseResponse(new Error("Connection closed"));
  assert.equal(await repeated, false);
  assert.equal(getComposerInputValue(paneEl("composer-input")), "same prompt");

  // A queue update can arrive before the initial thread hydrate.
  thread.status = "running";
  delete state.queueByThread[thread.id];
  setComposerInputValue(paneEl("composer-input"), "already queued");
  const queued = sendCurrentMessage(pane, "queue");
  state.queueByThread[thread.id] = [{ id: "q_echo", content: "already queued" }];
  loseResponse(new Error("Connection closed"));
  assert.equal(await queued, true);
  assert.equal(getComposerInputValue(paneEl("composer-input")), "");

  // An old item from hydration is not a receipt for this send.
  delete state.queueByThread[thread.id];
  setComposerInputValue(paneEl("composer-input"), "already queued");
  const staleQueue = sendCurrentMessage(pane, "queue");
  state.queueByThread[thread.id] = [{ id: "q_old", content: "already queued", created_at: "2020-01-01T00:00:00Z" }];
  loseResponse(new Error("Connection closed"));
  assert.equal(await staleQueue, false);
  assert.equal(getComposerInputValue(paneEl("composer-input")), "already queued");

  // A queued turn (including a pending approval) can leave the queue and become
  // a server user message before HTTP fails. Old rows with the same text must not match.
  state.queueByThread[thread.id] = [];
  for (const mode of ["queue", "auto"]) {
    thread.status = "idle";
    thread.pending_request = mode === "auto" ? { owner: "user", status: "pending", approval: {} } : null;
    const text = "Dequeued " + mode;
    state.messagesByThread[thread.id].push({ id: "old_" + mode, role: "user", content: text });
    setComposerInputValue(paneEl("composer-input"), text);
    const failed = sendCurrentMessage(pane, mode);
    state.messagesByThread[thread.id].push({ id: "channel_" + mode, role: "user", content: text, channel_origin: { source: "feishu" } });
    state.queueByThread[thread.id] = [{ id: "report_" + mode, sender_role: "worker_report", content: text }];
    loseResponse(new Error("Connection closed"));
    assert.equal(await failed, false);
    assert.equal(getComposerInputValue(paneEl("composer-input")), text);

    const accepted = sendCurrentMessage(pane, mode);
    assert.ok(!state.messagesByThread[thread.id].some(m => m._optimistic && m.content === text));
    reconcileServerMessage(thread.id, { id: "new_" + mode, role: "user", content: text });
    loseResponse(new Error("Connection closed"));
    assert.equal(await accepted, true);
    assert.equal(getComposerInputValue(paneEl("composer-input")), "");
  }
  thread.pending_request = null;
  clearPostSendSync(thread.id);

  // 4. Stale local running state contradicted by HTTP action="started":
  //    triggers immediate GET /api/threads/{id} resync + WS liveness ping!
  thread.status = "running";
  const callsBefore = fetchCalls.length;
  const pingsBefore = pings.length;
  fetchHandler = async (url, opts) => {
    if (opts.method === "POST") {
      return {
        ok: true,
        status: 200,
        json: async () => ({
          ok: true,
          action: "started",
          user_message_id: "msg_u3",
          user_message: { id: "msg_u3", thread_id: thread.id, role: "user", content: "after stale", status: "done" },
          queue: [],
        }),
      };
    }
    return {
      ok: true,
      status: 200,
      json: async () => ({
        thread: { ...thread, status: "running", updated_at: "2026-11-29T10:00:00Z" },
        messages: [
          { id: "msg_0", thread_id: thread.id, role: "assistant", content: "Ready", status: "done" },
          { id: "msg_u1", thread_id: thread.id, role: "user", content: "draft", status: "done" },
          { id: "msg_a1", thread_id: thread.id, role: "assistant", content: "Finished old reply", status: "done" },
          { id: "msg_u3", thread_id: thread.id, role: "user", content: "after stale", status: "done" },
        ],
        queue: [],
        approvals: [],
      }),
    };
  };
  setComposerInputValue(paneEl("composer-input"), "after stale");
  assert.equal(await sendCurrentMessage(pane, "auto"), true);
  await new Promise((r) => setTimeout(r, 20));
  assert.ok(pings.length > pingsBefore, "contradicted running state must probe WS liveness");
  assert.ok(
    fetchCalls.slice(callsBefore).some((c) => c.method === "GET" && c.url.includes(`/api/threads/${thread.id}`)),
    "contradicted running state must trigger immediate thread hydrate"
  );
  assert.equal(state.messagesByThread[thread.id].find((m) => m.id === "msg_a1")?.status, "done");
  clearWsTimers();
  clearPostSendSync(thread.id);
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
""")

    def test_load_status_isolates_pane_refresh_and_invalidates_stale_snapshots(self) -> None:
        self.run_frontend_node(r"""
const { beginSnapshotSync, renderLoadStatus } = win.helpers;
const nodes = {};
const el = id => nodes[id] ??= {
  dataset: {}, setAttribute(k, v) { this[k] = v; }, removeAttribute(k) { delete this[k]; },
};
sandbox.document.getElementById = el;
const timers = new Set();
sandbox.setTimeout = (fn, ms) => { fn.delay = ms; timers.add(fn); return fn; };
sandbox.clearTimeout = fn => timers.delete(fn);
state.activeProjectId = "garden";
const pane = name => ({ root: el(name), el: id => el(name + "-" + id), selectSeq: 1 });
const coord = conversationPanes.coordinator = pane("coord");
const worker = conversationPanes.worker = pane("worker");
const live = pane => pane.el("project-load-status")["aria-live"];
const status = pane => pane.el("project-load-status").role;
coord.loadPhase = "loading";
worker.loadPhase = "refreshing";
renderLoadStatus();
assert.deepEqual([live(coord), live(worker)], ["polite", "polite"]);
coord.loadPhase = worker.loadPhase = "";
state.projectTransition = { phase: "loading" };
renderLoadStatus();
assert.deepEqual([live(coord), live(worker)], ["polite", "off"]);
state.projectTransition = null;
let retries = 0;
const offline = beginSnapshotSync(() => retries++);
assert.equal(el("app").dataset.projectLoad, "error");
assert.equal(status(coord), "alert");
assert.deepEqual([live(coord), live(worker)], ["assertive", "off"]);
coord.root.hidden = true;
renderLoadStatus();
assert.equal(coord.el("project-load-status").hidden, true);
assert.equal(status(worker), "alert");
assert.equal(live(worker), "assertive");
worker.el("btn-project-retry").onclick();
assert.equal(retries, 1);
coord.root.hidden = false;
worker.loadPhase = "refreshing";
renderLoadStatus();
assert.equal(live(worker), "polite");
assert.equal(worker.el("message-list")["aria-busy"], "true");
assert.equal(coord.el("message-list")["aria-busy"], undefined);
assert.equal(timers.size, 1);
const [first] = timers;
assert.equal(first.delay, 3500);
timers.delete(first);
first();
assert.equal(first.delay, 1000);
assert.ok(worker.el("load-elapsed").textContent);
assert.ok(!coord.el("load-elapsed").textContent);
worker.selectSeq++;
renderLoadStatus();
assert.equal(worker.el("load-elapsed").textContent, "");
assert.equal(timers.has(first), false);
assert.equal(timers.size, 1);
worker.loadPhase = "";
renderLoadStatus();
assert.equal(timers.size, 0);
assert.equal(el("app").dataset.projectLoad, "error");
const online = beginSnapshotSync();
offline();
assert.equal(el("app").dataset.projectLoad, "refreshing");
assert.equal(coord.el("message-list")["aria-busy"], "true");
assert.deepEqual([live(coord), live(worker)], ["polite", "off"]);
assert.equal(timers.size, 2);
coord.root.hidden = true;
renderLoadStatus();
assert.equal(status(worker), "status");
assert.equal(live(worker), "polite");
assert.equal(timers.size, 1);
assert.equal(coord.el("project-load-status").hidden, true);
assert.equal(coord.el("message-list")["aria-busy"], undefined);
assert.equal(worker.el("message-list")["aria-busy"], "true");
state.projectVisit++;
renderLoadStatus();
online(() => {});
assert.equal(el("app").dataset.projectLoad, undefined);
assert.equal(worker.el("project-load-status").hidden, true);
assert.equal(timers.size, 0);
""")

    def test_switch_cache_epoch_and_inflight_invalidation(self) -> None:
        self.run_frontend_node(r"""
const {beginCacheRead, finishCacheRead, isFresh, projectSnapshotCache, trackCacheEvent} = win.helpers;
sandbox.WebSocket = class { static OPEN = 1; };
state.ws = {readyState: 1};
const pid = "proj_test", tid = "thr_test";
const snap = {threads: [{id: tid}]};
projectSnapshotCache.set(pid, snap);
const page = getThreadHistoryState(tid);
const pending = beginCacheRead(pid);
state.wsSessionReady = true;
finishCacheRead(pending, snap);
assert.equal(isFresh(snap), false, "a GET before hello cannot certify a cache");
for (const event of ["message.delta", "message.split", "thread.read", "thread.plan",
                     "message.done", "approval.updated", "choice.updated", "queue.updated"]) {
  const a = beginCacheRead(pid), b = beginCacheRead(tid);
  trackCacheEvent(event, {project_id: pid, thread_id: tid});
  finishCacheRead(a, snap);
  finishCacheRead(b, page);
  assert.equal(isFresh(snap), false, event);
  assert.equal(isFresh(page), false, event);
}
const old = beginCacheRead(pid);
state.wsSessionEpoch++;
finishCacheRead(old, snap);
assert.equal(isFresh(snap), false);
finishCacheRead(beginCacheRead(pid), snap);
assert.ok(isFresh(snap));
state.ws.readyState = 2;
assert.equal(isFresh(snap), false, "closing before the close callback");
state.ws.readyState = 1;
state.wsSessionEpoch++;
assert.equal(isFresh(snap), false);
finishCacheRead(beginCacheRead(pid), snap);
trackCacheEvent("project.updated", {project: {id: pid, name: "Updated"}});
assert.equal(isFresh(snap), false);
""")

    def test_speculative_thread_rejects_bulk_updates_and_older_metadata(self) -> None:
        self.run_frontend_node(r"""
const {beginCacheRead, readPaneThread, trackCacheEvent} = win.helpers;
const tid = "thr_idle", pid = "proj_target";
const pane = {activeThreadId: tid, selectSeq: 1};
const summary = {id: tid, project_id: pid, driver: "current", updated_at: "2026-01-02"};
state.activeProjectId = pid;
state.projects = [{id: pid}];
sandbox.WebSocket = class { static OPEN = 1; };
state.ws = {readyState: 1};
state.wsSessionReady = true;
let calls = 0;
sandbox.fetch = async url => {
  assert.equal(url, "/api/threads/" + tid);
  calls++;
  return {ok: true, json: async () => ({thread: {...summary}, messages: []})};
};
(async () => {
  for (const scenario of ["older", "missing", "bulk", "current"]) {
    calls = 0;
    state.threads = [summary];
    const thread = {...summary};
    if (scenario !== "current") thread.driver = "outdated";
    if (scenario === "older") thread.updated_at = "2026-01-01";
    if (scenario === "missing") delete thread.updated_at;
    const speculative = {id: tid, read: beginCacheRead(tid), promise: Promise.resolve({thread, messages: []})};
    const loading = readPaneThread(pane, tid, 1, summary, null, speculative);
    if (scenario === "bulk") {
      beginCacheRead("thr_other");
      beginCacheRead(pid);
      trackCacheEvent("projects.updated", {runtime_role: "coordinator", projects: [{id: pid}]});
      assert.equal(state.cacheReads.size, 0);
    }
    await loading;
    assert.equal(state.threads[0].driver, "current", scenario);
    assert.equal(state.threads[0].updated_at, summary.updated_at, scenario);
    assert.equal(calls, scenario === "current" ? 0 : 1, scenario);
  }
})().catch(err => {console.error(err); process.exitCode = 1;});
""")

    def test_inactive_thread_settlements_and_gaps(self) -> None:
        self.run_frontend_node(r"""
const {beginCacheRead, finishCacheRead, isFresh, freshThread, projectSnapshotCache, trackCacheEvent} = win.helpers;
sandbox.WebSocket = class { static OPEN = 1; };
state.ws = {readyState: 1};
state.wsSessionReady = true;
state.activeProjectId = "proj_active";
const pid = "proj_test", tid = "thr_test";
const thread = {id: tid, role: "coordinator", status: "idle", unread_count: 3, updated_at: "01"};
const snap = {threads: [thread]};
projectSnapshotCache.set(pid, snap);
state.readDividerByThread[tid] = {messageId: "first"};
const row = (id, created_at, status = "done") => ({id, created_at, status, role: "assistant", thread_id: tid});
const emit = (type, data) => trackCacheEvent(type, {project_id: pid, thread_id: tid, ...data});
const reset = () => {
  state.loadedThreads.add(tid);
  finishCacheRead(beginCacheRead(pid), snap);
  finishCacheRead(beginCacheRead(tid), getThreadHistoryState(tid));
  state.messagesByThread[tid] = [row("first", "01")];
};
reset();
emit("message.created", {message: row("second", "02")});
emit("message.done", {message: row("third", "03")});
emit("message.done", {message: {...row("third", "03"), content: "Settled"}});
assert.deepEqual(state.messagesByThread[tid].map(m => m.id), ["first", "second", "third"]);
assert.equal(state.messagesByThread[tid].at(-1).content, "Settled");
assert.ok(isFresh(snap) && freshThread(thread));
assert.equal(thread.unread_count, 3);
assert.deepEqual(state.readDividerByThread[tid], {messageId: "first"});
assert.ok(!freshThread({...thread, is_running: true}));
for (const [event, data] of [
  ["message.done", {message: row("older", "00")}],
  ["message.created", {message: row("second", "02"), previous_message_id: "missing"}],
  ["message.created", {message: row("second", "02", "streaming")}],
  ["thread.updated", {thread: {...thread, history_after: "first"}}],
  ["thread.updated", {thread: {...thread, title: "A different title"}}],
  ["thread.updated", {thread: {...thread, remote_session_id: "reset"}}],
  ["thread.updated", {thread: {...thread, is_running: true}}],
  ...["message.delta", "message.split", "message.updated", "message.tool", "message.trace",
      "message.tool_call", "message.work_trace", "queue.updated", "thread.plan",
      "approval.updated", "choice.updated", "session.reset"].map(type => [type, {delta: "ignored"}]),
]) {
  reset();
  emit(event, data);
  emit("message.done", {message: row("third", "03")});
  assert.ok(!freshThread(thread), event);
  assert.deepEqual(state.messagesByThread[tid], [row("first", "01")], event);
}
reset();
state.messagesByThread[tid].push(row("second", "02", "streaming"));
emit("message.done", {message: row("third", "03")});
assert.ok(!state.messagesByThread[tid].some(m => m.status === "streaming"));
assert.ok(!freshThread(thread));
for (const event of ["message.delta", "message.replace", "message.tool", "message.trace"]) {
  reset();
  state.historyByThread[tid].dirty = true;
  state.messagesByThread[tid].push({...row("live", "02", "streaming"), content: "First fragment"});
  emit(event, {message_id: "live", delta: "Missing fragment"});
  assert.deepEqual(state.messagesByThread[tid], [row("first", "01")], event);
  assert.ok(!state.loadedThreads.has(tid) && !state.historyByThread[tid], event);
}
""")

    def test_prefetch_lru_protects_mounted_panes_and_drafts(self) -> None:
        self.run_frontend_node(r"""
const {beginCacheRead, installPrefetchedThread, touchLoadedThread, MAX_INACTIVE_THREADS} = win.helpers;
const {approvalsByThread, pendingApprovalDecisions, approvalSelections,
       choicesByThread, choiceDrafts, inFlightChoices} = win.helpers;
sandbox.WebSocket = class { static OPEN = 1; };
state.ws = {readyState: 1};
state.wsSessionReady = true;
const load = id => installPrefetchedThread({
  thread: {id, role: "coordinator"}, messages: [], previous_message_id: "older",
}, beginCacheRead(id));
conversationPanes.coordinator = {activeThreadId: "mounted"};
load("mounted");
const protectedIds = ["approving", "selected", "answering", "typed", "checked"];
for (const id of protectedIds) {
  load(id);
  approvalsByThread.set(id, new Map([[id, {id}]]));
  choicesByThread.set(id, new Map([[id, {id}]]));
}
pendingApprovalDecisions.add("approving");
approvalSelections.add("selected");
inFlightChoices.add("answering");
choiceDrafts.set("typed", {ids: new Set(), text: "Unsent answer"});
choiceDrafts.set("checked", {ids: new Set(["option"]), text: ""});
for (let i = 0; i < MAX_INACTIVE_THREADS; i++) load("thr_" + i);
state.draftsByThread.thr_1 = "Unsent";
approvalsByThread.set("thr_1", new Map([["approval", {id: "approval"}]]));
choicesByThread.set("thr_1", new Map([["choice", {id: "choice"}]]));
// Rendering an untouched pending card also allocates an empty draft.
choiceDrafts.set("choice", {ids: new Set(), text: "", expanded: false});
touchLoadedThread("thr_0");
load("new");
assert.ok(state.loadedThreads.has("mounted") && state.loadedThreads.has("thr_0"));
for (const id of protectedIds) {
  assert.ok(state.loadedThreads.has(id) && approvalsByThread.has(id) && choicesByThread.has(id), id);
}
assert.equal(state.loadedThreads.size, MAX_INACTIVE_THREADS + 1 + protectedIds.length);
assert.ok(!approvalsByThread.has("thr_1") && !choicesByThread.has("thr_1") && !choiceDrafts.has("choice"));
assert.ok(!state.loadedThreads.has("thr_1"));
for (const cache of [state.messagesByThread, state.queueByThread, state.historyByThread]) {
  assert.ok(!("thr_1" in cache));
}
assert.equal(state.historyByThread.new.previousMessageId, "older");
assert.equal(state.draftsByThread.thr_1, "Unsent");
assert.equal(Object.keys(state.readDividerByThread).length, 0);
assert.equal(state.readRequests.size, 0);
pendingApprovalDecisions.clear();
approvalSelections.clear();
inFlightChoices.clear();
choiceDrafts.clear();
touchLoadedThread("new");
for (const id of protectedIds) {
  assert.ok(!state.loadedThreads.has(id) && !approvalsByThread.has(id) && !choicesByThread.has(id), id);
}
""")

    def test_ws_hello_cursor_initialization_and_ping_pong_watchdog(self) -> None:
        self.run_frontend_node(r"""
const connDot = { className: "" };
sandbox.document.getElementById = (id) => (id === "conn-dot" ? connDot : null);
sandbox.window.__terraceWsTiming = {
  pingIntervalMs: 30,
  pongTimeoutMs: 45,
  retryBaseMs: 20,
  retryMaxMs: 60,
};

// 1. applyWsHello initializes epoch & seq even when resync_required is false,
//    and never skips replayed events.
state.lastWsEpoch = "";
state.lastWsSeq = 0;
state.wsNeedsSnapshot = false;
state.activeProjectId = "proj_1";
assert.equal(applyWsHello({ epoch: "ep_a", latest_seq: 12, replayed: 0, resync_required: false }), false);
assert.equal(state.lastWsEpoch, "ep_a");
assert.equal(state.lastWsSeq, 12);

// Clean reconnect with 3 replayed events keeps cursor at latest_seq - replayed = 12 so 13, 14, 15 are processed.
assert.equal(applyWsHello({ epoch: "ep_a", latest_seq: 15, replayed: 3, resync_required: false }), false);
assert.equal(state.lastWsEpoch, "ep_a");
assert.equal(state.lastWsSeq, 12);

// Epoch change forces resync even if resync_required were false.
assert.equal(applyWsHello({ epoch: "ep_b", latest_seq: 4, replayed: 0, resync_required: false }), true);
assert.equal(state.lastWsEpoch, "ep_b");
assert.equal(state.lastWsSeq, 4);

// 2. Ping/pong watchdog keeps responsive socket alive and kills/reconnects zombie socket.
const sockets = [];
class FakeWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSING = 2;
  static CLOSED = 3;
  constructor(url) {
    this.url = url;
    this.readyState = FakeWebSocket.OPEN;
    this.sent = [];
    this.closed = false;
    sockets.push(this);
  }
  send(data) {
    this.sent.push(data);
    if (this.respondToPing && data === "ping") {
      setTimeout(() => {
        if (!this.closed && this.onmessage) {
          this.onmessage({ data: JSON.stringify({ type: "pong", epoch: "ep_live" }) });
        }
      }, 5);
    }
  }
  close() {
    if (this.closed) return;
    this.closed = true;
    this.readyState = FakeWebSocket.CLOSED;
    if (this.onclose) this.onclose();
  }
}
sandbox.WebSocket = FakeWebSocket;
sandbox.window.WebSocket = FakeWebSocket;

(async () => {
  state.activeProjectId = null;
  state.lastWsEpoch = "";
  state.lastWsSeq = 0;
  state.wsNeedsSnapshot = false;

  connectWs();
  const s1 = sockets[0];
  s1.respondToPing = true;
  s1.onopen();
  s1.onmessage({ data: JSON.stringify({ type: "ws.hello", data: { epoch: "ep_live", latest_seq: 5, replayed: 0, resync_required: false } }) });
  assert.equal(state.lastWsEpoch, "ep_live");
  assert.equal(state.lastWsSeq, 5);
  assert.equal(connDot.className, "conn-dot ok");

  // Wait > 1 ping + pong cycle: healthy socket stays open and receives pong.
  await new Promise((r) => setTimeout(r, 95));
  assert.equal(s1.closed, false, "responsive socket should remain open");
  assert.ok(s1.sent.includes("ping"), "client must send ping heartbeat");
  assert.equal(sockets.length, 1);

  // Now freeze s1 (stop replying to ping -> zombie socket).
  s1.respondToPing = false;
  await new Promise((r) => setTimeout(r, 120));
  assert.equal(s1.closed, true, "zombie socket must be closed by pong timeout watchdog");
  assert.ok(sockets.length >= 2, "watchdog must immediately open a reconnect socket");
  assert.equal(state.wsNeedsSnapshot, true, "zombie reconnect must request full snapshot resync");
  assert.equal(sockets[1].url.includes("epoch="), false, "snapshot reconnect omits stale cursor");
  clearWsTimers();
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
""")

    def test_external_conversation_filter(self) -> None:
        self.run_frontend_node(r"""
const {isExternalMessage} = win.helpers;
const outbound = (role, mode, delivery_status) => ({role, channel_origin: {outbound: {mode, delivery_status}}});
assert.ok(isExternalMessage({role: "user", channel_origin: {source: {sender: {}}}}));
assert.ok(isExternalMessage({role: "channel_outbound"}));
for (const role of ["assistant", "channel_outbound"]) {
  assert.ok(!isExternalMessage(outbound(role, "silent", "suppressed")));
  for (const status of ["pending", "sent", "dead", "recorded"]) {
    assert.ok(isExternalMessage(outbound(role, status === "recorded" ? "mirrored" : "reply", status)));
  }
}
for (const role of ["user", "assistant", "system", "peer_request", "handoff", "worker_report"]) {
  assert.ok(!isExternalMessage({role, content: "Internal"}));
}
""")

    def test_channel_delivery_and_stream_order(self) -> None:
        self.run_frontend_node(r"""
const {channelBadges, reconcileMessageOrder} = win.helpers;
const live = {id: "live", role: "assistant", status: "streaming", created_at: "2026-03-08T04:00:00Z"};
const card = {id: "out", role: "channel_outbound", status: "done", created_at: "2026-03-08T04:00:01Z",
  channel_origin: {outbound: {mode: "proactive", delivery_status: "pending"}}};
const thread = {id: "chat", status: "waiting_user", is_running: true, updated_at: card.created_at};
for (const messages of [[live, card], [card, live]]) {
  const result = reconcileMessageOrder(messages, thread);
  assert.deepEqual(result, [live, card]);
}
assert.equal(channelBadges(undefined), "");
i18n.setLang("en");
for (const [delivery_status, label] of [
    ["pending", "Sending…"], ["sent", "Sent to channel"], ["dead", "Delivery failed"],
    ["recorded", "Sent externally"]]) {
  const html = channelBadges({delivery_status, content_kind: "card"});
  assert.ok(html.includes(label) && html.includes("Card"));
  assert.ok(!channelBadges({delivery_status, content_kind: "text"}).includes("msg-channel-kind"));
}
assert.match(channelBadges({mode:"silent", silent_reason:"binding_disabled", delivery_status:"suppressed"}), /Silent · not sent to channel/);
i18n.setLang("zh");
assert.match(channelBadges({mode:"silent"}), /静默 · 未发送至通道/);
""")

    def test_refresh_drops_omitted_streams_and_orders_concurrent_updates(self) -> None:
        self.run_frontend_node(r"""
const row = (id, us, status = "done") => ({id, status, role: "assistant", content: id,
  created_at: "2026-01-02T03:04:05." + String(us).padStart(6, "0") + "Z"});
const old = row("old", 1), ghost = row("ghost", 2, "streaming");
const first = row("first", 3), last = {...row("last", 5), role: "user"};
const cache = [old, ghost, first];
const page = [first, last];
const ids = (messages) => Array.from(messages, m => m.id);
assert.deepEqual(ids(mergeThreadMessages(cache, page)), ["first", "last"]);
assert.deepEqual(ids(mergeThreadMessages(cache, [])), []);
for (const incoming of [page, [first, {...ghost, status: "interrupted", created_at: last.created_at}]]) {
  const merged = mergeThreadMessages(cache, incoming, undefined, {preserveOlderPrefix: true});
  assert.deepEqual(ids(merged), ids(incoming));
  assert.ok(merged.every(m => m.status !== "streaming"));
}
const boundary = mergeThreadMessages([old, ghost], page, undefined,
  {preserveOlderPrefix: true, previousMessageId: ghost.id});
assert.deepEqual(ids(boundary), ["first", "last"]);
// Even a settled boundary cannot make a prefix with a missing settlement contiguous.
assert.deepEqual(ids(mergeThreadMessages(cache, [last], undefined,
  {preserveOlderPrefix: true, previousMessageId: first.id})), ["last"]);

// A late event can precede the last server row, even with no split.
const live = row("live", 4, "streaming");
const late = {...row("late", 5), role: "user"};
const pending = {...row("pending", 6, "streaming"), created_at: ""};
const prior = snapshotMessageState([...cache, pending]);
assert.deepEqual(ids(mergeThreadMessages([...cache, pending, live, late], page, prior)),
  ["first", "live", "last", "late"]);
// The final pass must notice in-place events as well as new objects.
for (const update of [{content: "Text delta"}, {work_trace: [{text: "Step"}]},
    {tool_calls: [{status: "running"}]}, {wait_started_ms: 42}, {waited_ms: 12},
    {created_at: live.created_at}]) {
  const message = {...live, created_at: ""};
  const before = snapshotMessageState([message]);
  Object.assign(message, update);
  const merged = mergeThreadMessages([message], page, before);
  assert.ok(merged.includes(message));
  assert.deepEqual(ids(merged), update.created_at ? ["first", "live", "last"] : ["first", "last", "live"]);
  assert.deepEqual(ids(mergeThreadMessages(merged, page)), ["first", "last"]);
}
""")

    def test_refresh_does_not_revive_superseded_or_interrupted_turns(self) -> None:
        self.run_history_node(r"""
const stale = {...mkMsg(1), content: "", status: "streaming", tool_calls: []};
const interrupted = {...stale, status: "interrupted"};
const current = {...mkMsg(3), content: "", status: "streaming"};
const active = rows => Array.from(rows.filter(m => m.status === "streaming"), m => m.id);
assert.deepEqual(active(mergeThreadMessages([interrupted], [stale])), []);
assert.equal(mergeThreadMessages([stale], [interrupted])[0].status, "interrupted");
// A cached stream may change in place while a different turn starts.
const prior = snapshotMessageState([stale]);
stale.work_trace = [{kind: "thinking", text: "Working"}];
for (const latest of [current, mkMsg(3)]) {
  const expected = latest === current ? [current.id] : [];
  assert.deepEqual(active(mergeThreadMessages([stale], [mkMsg(2), latest], prior)), expected);
  assert.deepEqual(active(mergeThreadMessages([latest], [stale], new Map())), expected);
}
// A newer user message by itself can be an input to a still-running native turn.
assert.deepEqual(active(mergeThreadMessages([stale], [mkMsg(2)], prior)), [stale.id]);
const thread = {status: "idle", updated_at: mkMsg(2).created_at};
assert.deepEqual(active(mergeThreadMessages([stale], [mkMsg(2)], prior, {thread})), []);
assert.deepEqual(active(mergeThreadMessages([current], [mkMsg(2)], new Map(), {thread})), [current.id]);
// Preview insertion order is not transcript order. A late create cannot
// overwrite a cached settlement while the latest page is pending.
const pane = {activeThreadId: stale.thread_id, cachedMessages: [interrupted, mkMsg(2)]};
state.messagesByThread[pane.activeThreadId] = [current, stale, mkMsg(0)];
const preview = win.helpers.activeConversationMessages(pane);
assert.deepEqual(Array.from(preview, m => m.id), [0, 1, 2, 3].map(i => mkMsg(i).id));
assert.equal(preview[1].status, "interrupted");
assert.deepEqual(active(preview), [current.id]);
""")

    def test_ws_heartbeat_refresh_is_project_scoped(self) -> None:
        self.run_history_node(r"""
sandbox.document.documentElement = makeNode("html");
sandbox.WebSocket = class { static OPEN = 1; };
sandbox.setInterval = sandbox.setTimeout = () => 0;
sandbox.fetch = async () => ({ok: true, json: async () => ({projects: []})});
state.activeProjectId = "proj_current";
let panelChecks = 0;
Object.defineProperty(sandbox.document.getElementById("heartbeat-panel"), "open", {
  get() { panelChecks++; return false; }
});
connectWs();
for (const type of ["schedule.updated", "schedule.settled", "schedule.delta"]) {
  const emit = project_id => state.ws.onmessage({data: JSON.stringify({type, data: {project_id}})});
  panelChecks = 0;
  emit("proj_other");
  emit("");
  assert.equal(panelChecks, 0);
  emit("proj_current");
  assert.equal(panelChecks, 1);
}
clearWsTimers();
""")

    def test_ws_only_latest_assistant_can_be_live(self) -> None:
        self.run_history_node(r"""
sandbox.document.documentElement = makeNode("html");
conversationPanes.coordinator = {name: "coordinator", root: makeNode(), el: sandbox.document.getElementById};
sandbox.WebSocket = class { static OPEN = 1; };
sandbox.setInterval = sandbox.setTimeout = () => 0;
sandbox.fetch = async () => ({ok: true, json: async () => ({projects: []})});
connectWs();
const tid = "thr_hist";
const emit = (type, data) => state.ws.onmessage({data: JSON.stringify({type, data: {thread_id: tid, ...data}})});
const live = i => ({...mkMsg(i), status: "streaming", content: "", tool_calls: []});
const ids = () => Array.from(state.messagesByThread[tid], m => m.id);
const active = () => Array.from(state.messagesByThread[tid].filter(m => m.status === "streaming"), m => m.id);
for (const type of ["message.created", "message.updated", "message.split"]) {
  state.messagesByThread[tid] = [mkMsg(0), live(1), mkMsg(2)];
  emit(type, {message: live(3)});
  assert.deepEqual(active(), [mkMsg(3).id]);
  emit(type, {message: live(1), after_id: "absent"});
  assert.deepEqual(active(), [mkMsg(3).id]);
  emit("message.delta", {message_id: mkMsg(1).id, delta: "Late"});
  assert.deepEqual(active(), [mkMsg(3).id]);
  emit("message.done", {message: {...mkMsg(1), status: "interrupted", content: "Partial"}});
  assert.deepEqual(ids(), [0, 1, 2, 3].map(i => mkMsg(i).id));
  assert.equal(state.messagesByThread[tid][1].content, "Partial");
  emit(type, {message: live(1)});
  assert.deepEqual(active(), [mkMsg(3).id]);
}
// Replaying a split without its input still places both segments by server time.
state.messagesByThread[tid] = [mkMsg(0), mkMsg(2), mkMsg(4)];
emit("message.split", {before: mkMsg(1), message: live(3), after_id: "absent"});
assert.deepEqual(ids(), [0, 1, 2, 3, 4].map(i => mkMsg(i).id));
// A pre-split fallback notice must not move the continuing ID back in time.
const moved = {...live(3), content: "After the input"};
emit("message.updated", {message: moved});
emit("message.updated", {message: {...live(1), id: moved.id, content: "Before the input"}});
assert.deepEqual(ids(), [0, 1, 2, 3, 4].map(i => mkMsg(i).id));
assert.equal(state.messagesByThread[tid][3].created_at, moved.created_at);
assert.equal(state.messagesByThread[tid][3].content, moved.content);
emit("message.done", {message: mkMsg(5)});
assert.deepEqual(active(), []);
// A split whose input has already paged out must not move the cursor,
// even when there is no subsequent assistant to disprove the stream.
state.historyByThread[tid] = {hasMore: true};
state.messagesByThread[tid] = [mkMsg(4)];
emit("message.split", {before: mkMsg(1), message: live(3), after_id: "absent"});
assert.deepEqual(ids(), [mkMsg(4).id]);
emit("message.split", {before: mkMsg(3), message: live(5), after_id: mkMsg(4).id});
assert.deepEqual(ids(), [mkMsg(4).id, mkMsg(5).id]);
emit("message.split", {message: live(3), after_id: "absent"});
assert.deepEqual(active(), [mkMsg(5).id]);
for (const status of ["idle", "waiting_user"]) {
  const thread = {id: tid, role: "coordinator", status, updated_at: mkMsg(4).created_at};
  state.threads = [thread];
  state.messagesByThread[tid] = [mkMsg(2), live(3)];
  emit("thread.updated", {thread: {...thread, is_running: true}});
  assert.deepEqual(active(), [mkMsg(3).id]);
  state.threads = [thread]; // A summary already reported the transition.
  emit("thread.updated", {thread});
  assert.deepEqual(active(), []);
  emit("message.updated", {message: live(3)});
  assert.deepEqual(active(), [], "an unmounted thread must still reject older replays");
}
clearWsTimers();
""")

    def test_refresh_keeps_unlocated_placeholder_after_latest_server_time(self) -> None:
        self.run_frontend_node(r"""
const row = (id, sec) => ({id, status: "streaming", created_at: sec ? "2026-01-02T03:04:0" + sec + "Z" : ""});
const page = [row("first", 3), row("last", 5)];
const events = [row("mid", 4), row("pending")];
const merged = mergeThreadMessages(events, page, new Map());
assert.deepEqual(Array.from(merged, m => m.id), ["first", "mid", "last", "pending"]);
""")

    def test_first_page_ignores_replays_from_before_the_history_cursor(self) -> None:
        self.run_frontend_node(r"""
const row = (id, sec) => ({id, status: "streaming", created_at: "2026-01-02T03:04:0" + sec + "Z"});
const page = [row("first", 3), row("last", 5)];
const events = [row("archive", 1), row("tie", 3), row("live", 6)];
const ids = (opts) => Array.from(mergeThreadMessages(events, page, new Map(), opts), m => m.id);
assert.deepEqual(ids({previousMessageId: "gap"}), ["first", "tie", "last", "live"]);
assert.deepEqual(ids({}), ["archive", "first", "tie", "last", "live"]);
""")

    def test_steer_reconnect_keeps_the_moved_row_separate(self) -> None:
        self.run_frontend_node(r"""
const original = {id: "live", created_at: "2026-01-02T03:04:05.000000Z", status: "streaming",
  role: "assistant", content: "Early text", tool_calls: [{id: "tool"}],
  work_trace: [{kind: "commentary", text: "Early progress"}]};
const before = {...original, id: "before", status: "done"};
const input = {id: "new", role: "user", status: "done", content: "Next"};
const moved = {id: "live", created_at: "2026-01-02T03:04:05.000002Z", role: "assistant",
  status: "streaming", content: "", tool_calls: []};
// A missed split keeps the live ID. Earlier text, tools and trace now belong to before.
for (const status of ["streaming", "done"]) {
  const fresh = [before, input, {...moved, status}];
  const merged = mergeThreadMessages([original], fresh);
  assert.equal(JSON.stringify(merged), JSON.stringify(fresh));
}
// Conversely, a stale request can arrive after the split event.
const current = [before, input, moved];
const first = {id: "first", role: "user", status: "done", content: "First"};
assert.equal(JSON.stringify(mergeThreadMessages(current, [first, original], new Map())),
  JSON.stringify([first, ...current]));
""")

    def test_steer_reconnect_merges_the_whole_page_after_a_split(self) -> None:
        self.run_frontend_node(r"""
// Server timestamps can be only a microsecond apart. A split gives the old
// timestamp to "before" and moves the same live ID past the new input.
const row = (id, us) => ({id, role: "user", status: "done", content: id,
  created_at: "2026-01-02T03:04:05." + String(us).padStart(6, "0") + "Z"});
const assistant = (id, us, text) => ({...row(id, us), role: "assistant", content: "",
  work_trace: [{kind: "commentary", text}]});
const first = row("first", 1);
const before = assistant("before", 2, "First update");
const original = {...before, id: "live", status: "streaming"};
const remote = row("remote", 3);
const input = row("input", 4);
const moved = {...assistant("live", 5, "Second update"), status: "streaming"};
const snapshot = [first, original, remote];
const split = [before, input, moved];
const check = (cache, page, atRequest, expected, options) => {
  const merged = mergeThreadMessages(cache, page, new Map(atRequest.map(message => [message.id, {message}])), options);
  assert.deepEqual(Array.from(merged, m => m.id), expected.map(m => m.id));
  assert.equal(JSON.stringify(merged), JSON.stringify(expected));
};
check([first, ...split], snapshot, [], [first, before, remote, input, moved]);

// A second split and settlement beat the same response. Keep subsequent WS
// rows, including an update to a row also present in the response.
const middle = {...moved, id: "middle", status: "done"};
const second = row("second", 7);
const answer = {...row("live", 8), role: "assistant", content: "Finished"};
const later = row("later", 9);
const changed = {...first, content: "Edited"};
const another = row("another", 6);
const tail = [middle, second, answer, later];
check([changed, before, input, ...tail], [...snapshot, another], [first, original],
  [changed, before, remote, input, middle, another, second, answer, later]);

// A refresh retains only a contiguous older page. An obsolete row inside
// the refreshed range must disappear, even when the live ID moved.
const old = row("old", 0);
const deleted = row("deleted", 3);
const cached = [old, first, before, deleted, input, moved];
const prior = [old, first, original, deleted];
const ordered = [first, before, remote, input, moved];
check(cached, snapshot, prior, ordered);
check(cached, snapshot, prior, [old, ...ordered], {preserveOlderPrefix: true, previousMessageId: old.id});
// The moved ID at the head of a page is no longer a valid overlap anchor.
check(cached, [original, remote], prior, [old, ...ordered],
  {preserveOlderPrefix: true, previousMessageId: first.id});
check(cached, [original, remote], prior, ordered.slice(1),
  {preserveOlderPrefix: true, previousMessageId: "gap"});
""")

    def test_ws_message_split_places_rows_and_skips_newer_state(self) -> None:
        self.run_frontend_node(r"""
const connDot = { className: "" };
sandbox.document.getElementById = (id) => (id === "conn-dot" ? connDot : null);
const sockets = [];
class FakeWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSING = 2;
  static CLOSED = 3;
  constructor(url) { this.url = url; this.readyState = FakeWebSocket.OPEN; sockets.push(this); }
  send() {}
  close() { this.readyState = FakeWebSocket.CLOSED; }
}
sandbox.WebSocket = FakeWebSocket;
sandbox.window.WebSocket = FakeWebSocket;
state.activeProjectId = "proj_1";
state.lastWsEpoch = "";
state.lastWsSeq = 0;
connectWs();
const ws = sockets[0];
ws.onopen?.();
const deliver = (data) => ws.onmessage({ data: JSON.stringify({ type: "message.split", data }) });
const tid = "thr_split";
const ids = () => state.messagesByThread[tid].map((m) => m.id);
const split = {
  project_id: "proj_1", thread_id: tid, after_id: "u2",
  message: { id: "live", role: "assistant", content: "", status: "streaming" },
  before: { id: "before", role: "assistant", content: "Looking", status: "done" },
};

// The finished output takes the live row's place; the live row follows the input.
state.messagesByThread[tid] = [
  { id: "u1", role: "user", content: "First", status: "done" },
  { id: "live", role: "assistant", content: "Looking", status: "streaming" },
  { id: "u2", role: "user", content: "Second", status: "done" },
];
state.readDividerByThread[tid] = { messageId: "live", manual: false };
deliver(split);
assert.deepEqual(ids(), ["u1", "before", "u2", "live"]);
assert.equal(state.messagesByThread[tid][3].content, "");
assert.equal(state.readDividerByThread[tid].messageId, "before", "automatic divider moves above the earlier output");

// A late split after a refresh that already returned it must not touch newer rows.
state.messagesByThread[tid][3] = { id: "live", role: "assistant", content: "Answer", status: "done" };
deliver(split);
assert.deepEqual(ids(), ["u1", "before", "u2", "live"]);
assert.equal(state.messagesByThread[tid][3].content, "Answer");

// Nor may it replace a live row that has already settled.
state.messagesByThread[tid] = [
  { id: "u1", role: "user", content: "First", status: "done" },
  { id: "live", role: "assistant", content: "Final answer", status: "done" },
];
deliver(split);
assert.deepEqual(ids(), ["u1", "live"]);
assert.equal(state.messagesByThread[tid][1].content, "Final answer");

// A manual divider stays where the user put it.
state.messagesByThread[tid] = [
  { id: "live", role: "assistant", content: "Looking", status: "streaming" },
  { id: "u2", role: "user", content: "Second", status: "done" },
];
state.readDividerByThread[tid] = { messageId: "u2", manual: true };
deliver(split);
assert.deepEqual(ids(), ["before", "u2", "live"]);
assert.equal(state.readDividerByThread[tid].messageId, "u2");

// A late create locates a placeholder without undoing newer text or progress.
const event = (type, fields) => ws.onmessage({data: JSON.stringify({
  type: "message." + type, data: {project_id: "proj_1", thread_id: tid, ...fields},
})});
const row = (id, sec) => ({id, role: "user", status: "done", content: id,
  created_at: "2026-01-02T03:04:0" + sec + ".000000Z"});
const next = {...row("next", 3), role: "assistant", status: "streaming", content: ""};
const trace = [{kind: "commentary", text: "Checking"}];
const missingCreate = () => {
  state.messagesByThread[tid] = [row("first", 1), row("later", 4)];
  event("delta", {message_id: "next", delta: "draft", content_bytes: 5});
  event("replace", {message_id: "next", content: "Reply"});
  event("trace", {message_id: "next", work_trace: trace});
};
missingCreate();
event("created", {message: next});
assert.deepEqual(ids(), ["first", "next", "later"]);
const current = state.messagesByThread[tid][1];
assert.equal(current.created_at, next.created_at);
assert.equal(current.content, "Reply");
assert.equal(current.work_trace[0].text, "Checking");
// Settlement can also be our first notice of a missed split.
event("done", {message: {...next, created_at: row("new", 5).created_at, status: "done", content: "Finished"}});
assert.deepEqual(ids(), ["first", "later", "next"]);
assert.equal(state.messagesByThread[tid][2].content, "Finished");
assert.ok(!state.messagesByThread[tid][2].work_trace?.length);

// An unlocated delta cannot displace another live turn. Once the older
// turn settles, a late create must not reorder it past the new placeholder.
state.messagesByThread[tid] = [];
event("delta", {message_id: "next", delta: "Reply", content_bytes: 5});
event("delta", {message_id: "new", delta: "New", content_bytes: 3});
assert.deepEqual(ids(), ["next"]);
event("done", {message: {...next, status: "done", content: "Reply"}});
event("delta", {message_id: "new", delta: "New", content_bytes: 3});
event("created", {message: next});
assert.deepEqual(ids(), ["next", "new"]);

missingCreate();
event("done", {message: {...next, status: "done", content: "Finished"}});
assert.deepEqual(ids(), ["first", "next", "later"]);
assert.equal(state.messagesByThread[tid][1].work_trace[0].text, "Checking");
missingCreate();
deliver({...split, before: {...next, id: "closed", status: "done", content: "Reply"},
  after_id: "later", message: {...next, created_at: row("new", 5).created_at}});
assert.deepEqual(ids(), ["first", "closed", "later", "next"]);
assert.equal(state.messagesByThread[tid][3].content, "");
assert.equal(state.messagesByThread[tid][3].created_at, row("new", 5).created_at);

// Late events for unknown rows must not append old activity under newer rows.
for (const type of ["created", "updated", "done"]) {
  state.messagesByThread[tid] = [row("first", 1), row("later", 4)];
  event(type, {message: {...next, status: type === "created" ? "streaming" : "done"}});
  assert.deepEqual(ids(), ["first", "next", "later"]);
}
event("updated", {message: next});
event("delta", {message_id: next.id, delta: "Stale replay"});
assert.equal(state.messagesByThread[tid][1].status, "done");
assert.equal(state.messagesByThread[tid][1].content, "");

// A replay outside the loaded range must not move the pagination cursor
// past an unseen page of history.
state.historyByThread[tid] = {hasMore: true};
for (const type of ["created", "updated", "done"]) {
  const message = {...row("archive", 0), role: "assistant", status: type === "done" ? "interrupted" : "streaming"};
  event(type, {message});
  assert.deepEqual(ids(), ["first", "next", "later"]);
  event("delta", {message_id: message.id, delta: "Unlocated"});
  assert.deepEqual(ids(), ["first", "next", "later", "archive"]);
  event(type, {message});
  assert.deepEqual(ids(), ["first", "next", "later"]);
}
event("created", {message: {...next, id: "tie", status: "done", created_at: row("first", 1).created_at}});
assert.deepEqual(ids(), ["first", "tie", "next", "later"]);

// Neither boundary may use the provisional position to preserve a deleted prefix.
missingCreate();
const cache = state.messagesByThread[tid];
for (const [page, previousMessageId, expected] of [
  [[next, cache[1]], "gap", ["next", "later"]],
  [[row("new", 5)], "next", ["new"]],
]) {
  const merged = mergeThreadMessages(cache, page, undefined, {preserveOlderPrefix: true, previousMessageId});
  assert.deepEqual(Array.from(merged, m => m.id), expected);
}
clearWsTimers();
""")

    def test_macos_requires_explicit_one_time_code_fields(self) -> None:
        plist = plistlib.loads((APP_ROOT / "contrib/terrace-macos/Info.plist").read_bytes())
        self.assertIs(plist["NSAutoFillRequiresTextContentTypeForOneTimeCodeOnMac"], True)

    def test_non_auth_forms_and_inputs_disable_password_and_otp_autofill(self) -> None:
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        js = frontend_source("js")

        class FormControlParser(HTMLParser):
            def __init__(self) -> None:
                super().__init__()
                self.forms: list[tuple[int, dict[str, str | None]]] = []
                self.inputs: list[tuple[int, dict[str, str | None]]] = []
                self.textareas: list[tuple[int, dict[str, str | None]]] = []
                self.all_tags: list[tuple[int, str, dict[str, str | None]]] = []

            def handle_starttag(self, tag: str, attrs: list[tuple[str, str | None]]) -> None:
                line, _ = self.getpos()
                attr_map = {k.lower(): v for k, v in attrs}
                self.all_tags.append((line, tag.lower(), attr_map))
                if tag.lower() == "form":
                    self.forms.append((line, attr_map))
                elif tag.lower() == "input":
                    self.inputs.append((line, attr_map))
                elif tag.lower() == "textarea":
                    self.textareas.append((line, attr_map))

        parser = FormControlParser()
        parser.feed(html)

        self.assertGreater(len(parser.forms), 0)
        self.assertGreater(len(parser.inputs), 0)
        self.assertGreater(len(parser.textareas), 0)

        # Terrace delegates authentication to an external SSO proxy and has zero auth/OTP fields.
        for line, tag, attrs in parser.all_tags:
            ac = (attrs.get("autocomplete") or "").strip().lower()
            self.assertNotIn("one-time-code", ac, f"L{line} <{tag}> must not use autocomplete=one-time-code")
            if tag == "input":
                if attrs.get("id") == "stt-key":
                    self.assertEqual(attrs.get("type"), "password")
                    self.assertNotIn("value", attrs)
                    continue
                self.assertNotEqual(
                    (attrs.get("type") or "text").strip().lower(),
                    "password",
                    f"L{line} <input> must not use type=password",
                )

        for line, attrs in parser.forms:
            label = attrs.get("id") or f"line {line}"
            self.assertEqual(attrs.get("autocomplete"), "off", f"<form {label}> missing autocomplete='off'")

        non_text_input_types = {
            "file", "checkbox", "radio", "hidden", "datetime-local",
            "date", "time", "month", "week", "range", "color",
            "button", "submit", "reset", "image",
        }
        required_pm_attrs = {
            "data-lpignore": "true",
            "data-bwignore": "true",
            "data-protonpass-ignore": "true",
            "data-form-type": "other",
        }

        def assert_autofill_disabled(kind: str, line: int, attrs: dict[str, str | None]) -> None:
            label = attrs.get("id") or attrs.get("class") or f"line {line}"
            self.assertEqual(attrs.get("autocomplete"), "off", f"<{kind} {label}> missing autocomplete='off'")
            self.assertIn("data-1p-ignore", attrs, f"<{kind} {label}> missing data-1p-ignore")
            self.assertIn(attrs["data-1p-ignore"], (None, "", "true"), f"<{kind} {label}> invalid data-1p-ignore")
            for key, expected in required_pm_attrs.items():
                self.assertEqual(attrs.get(key), expected, f"<{kind} {label}> missing {key}='{expected}'")

        text_inputs_checked = 0
        for line, attrs in parser.inputs:
            input_type = (attrs.get("type") or "text").strip().lower()
            if input_type in non_text_input_types:
                continue
            text_inputs_checked += 1
            assert_autofill_disabled("input", line, attrs)
        self.assertGreater(text_inputs_checked, 0)

        textareas_by_id: dict[str, dict[str, str | None]] = {}
        for line, attrs in parser.textareas:
            assert_autofill_disabled("textarea", line, attrs)
            if attrs.get("id"):
                textareas_by_id[attrs["id"]] = attrs

        # Chat composer uses contenteditable="plaintext-only" rather than a form control so browser
        # password managers do not inject autofill overlays while keeping IME/typing/accessibility intact.
        self.assertNotIn("composer-input", textareas_by_id)
        composer_tags = [
            (tag, attrs) for _line, tag, attrs in parser.all_tags if attrs.get("id") == "composer-input"
        ]
        self.assertEqual(len(composer_tags), 1)
        composer_tag, composer_attrs = composer_tags[0]
        self.assertEqual(composer_tag, "div")
        self.assertEqual(composer_attrs.get("contenteditable"), "plaintext-only")
        self.assertEqual(composer_attrs.get("role"), "textbox")
        self.assertEqual(composer_attrs.get("aria-multiline"), "true")
        self.assertEqual(composer_attrs.get("tabindex"), "0")
        self.assertEqual(composer_attrs.get("aria-controls"), "composer-slash-menu")
        self.assertEqual(composer_attrs.get("aria-autocomplete"), "list")
        self.assertEqual(composer_attrs.get("aria-haspopup"), "listbox")
        self.assertEqual(composer_attrs.get("data-i18n-placeholder"), "composer.placeholderDefault")
        self.assertEqual(composer_attrs.get("data-i18n-aria"), "composer.placeholderDefault")
        self.assertTrue(composer_attrs.get("data-placeholder"))
        self.assertEqual(composer_attrs.get("aria-placeholder"), composer_attrs.get("data-placeholder"))
        self.assertEqual(composer_attrs.get("aria-label"), composer_attrs.get("data-placeholder"))
        self.assertEqual(composer_attrs.get("autocomplete"), "off")
        for forbidden_attr in ("name", "rows", "readonly", "placeholder"):
            self.assertNotIn(forbidden_attr, composer_attrs)
        self.assertNotEqual((composer_attrs.get("autocorrect") or "").strip().lower(), "off")
        self.assertNotEqual((composer_attrs.get("spellcheck") or "").strip().lower(), "false")

        # Worker pane clone and dynamically created forms/textareas in JS stay aligned.
        self.assertNotRegex(js, r'autocomplete\s*=\s*["\']one-time-code["\']|type\s*=\s*["\']password["\']')
        self.assertNotIn('worker.querySelector("#composer-input")?.setAttribute("name"', js)
        self.assertIn('const form = applyNoAutofillAttrs(document.createElement("form"));', js)
        self.assertIn('const ta = applyNoAutofillAttrs(document.createElement("textarea"));', js)
        diff_review_match = re.search(r'<textarea\b[^>]*class="diff-review-input"[^>]*>', js)
        self.assertIsNotNone(diff_review_match, "Expected dynamic diff-review-input textarea in static/app.js")
        diff_parser = FormControlParser()
        diff_parser.feed(diff_review_match.group(0))
        self.assertEqual(len(diff_parser.textareas), 1)
        assert_autofill_disabled("textarea", 0, diff_parser.textareas[0][1])
        self.assertNotIn("readonly", diff_parser.textareas[0][1])

        script = r"""
const fs = require("fs");
const vm = require("vm");
const assert = require("assert");

const appSrc = fs.readFileSync(process.argv[1], "utf8");
const m = /function applyNoAutofillAttrs\([^)]*\) \{[\s\S]*?\n  \}/.exec(appSrc);
if (!m) throw new Error("Missing applyNoAutofillAttrs");
const mod = { exports: {} };
vm.runInNewContext(`${m[0]}\nmodule.exports = { applyNoAutofillAttrs };`, { module: mod });
const { applyNoAutofillAttrs } = mod.exports;

function makeEl(tagName) {
  const attrs = {};
  return {
    tagName,
    attrs,
    setAttribute(k, v) { attrs[k] = String(v); },
  };
}

const form = applyNoAutofillAttrs(makeEl("FORM"));
assert.deepEqual(form.attrs, { autocomplete: "off" });

const ta = applyNoAutofillAttrs(makeEl("TEXTAREA"));
assert.deepEqual(ta.attrs, {
  autocomplete: "off",
  "data-1p-ignore": "",
  "data-lpignore": "true",
  "data-bwignore": "true",
  "data-protonpass-ignore": "true",
  "data-form-type": "other",
});
console.log("AUTOFILL_HELPER_OK");
"""
        res = subprocess.run(
            ["node", "-e", script, str(app_bundle_path())],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
        self.assertIn("AUTOFILL_HELPER_OK", res.stdout)

    def test_composer_contenteditable_helpers_and_i18n_via_node(self) -> None:
        self.run_frontend_node(r"""
function makeNode(kind, opts = {}) {
  if (kind === "text") {
    return { nodeType: 3, data: String(opts.data ?? "") };
  }
  const attrs = new Map(Object.entries(opts.attrs || {}));
  const el = {
    nodeType: 1,
    tagName: String(kind).toUpperCase(),
    childNodes: [],
    dataset: { ...(opts.dataset || {}) },
    contentEditable: opts.contentEditable ?? "inherit",
    get textContent() {
      return el.childNodes.map((n) => (n.nodeType === 3 ? n.data : n.textContent)).join("");
    },
    set textContent(v) {
      el.childNodes = v ? [makeNode("text", { data: v })] : [];
    },
    setAttribute(k, v) {
      attrs.set(k, String(v));
      if (k === "contenteditable" && opts.supportsPlaintextOnly !== undefined) {
        if (v === "plaintext-only") el.contentEditable = opts.supportsPlaintextOnly ? "plaintext-only" : "inherit";
        else el.contentEditable = String(v);
      }
    },
    getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
    removeAttribute(k) { attrs.delete(k); },
    replaceChildren(...nodes) { el.childNodes = nodes; },
    contains(target) {
      if (target === el) return true;
      return el.childNodes.some((n) => n === target || (n.nodeType === 1 && n.contains(target)));
    },
  };
  if (opts.children) el.childNodes = opts.children;
  return el;
}

sandbox.document.createTextNode = (data) => makeNode("text", { data });
sandbox.document.createElement = (tag) => makeNode(tag);

// 1. Feature detection: keeps plaintext-only when supported, falls back to true when unsupported.
const modern = makeNode("div", {
  attrs: { contenteditable: "plaintext-only" },
  contentEditable: "plaintext-only",
  supportsPlaintextOnly: true,
});
assert.equal(initComposerInput(modern), "plaintext-only");
assert.equal(modern.getAttribute("contenteditable"), "plaintext-only");

const legacy = makeNode("div", {
  attrs: { contenteditable: "plaintext-only" },
  contentEditable: "inherit",
  supportsPlaintextOnly: false,
});
assert.equal(initComposerInput(legacy), "true");
assert.equal(legacy.getAttribute("contenteditable"), "true");

// 2. Placeholder + aria-placeholder + aria-label sync and i18n.applyDomTranslations for contenteditable + form controls.
setComposerInputPlaceholder(modern, "Steer this thread…", "composer.placeholderRunning");
assert.equal(modern.getAttribute("data-placeholder"), "Steer this thread…");
assert.equal(modern.getAttribute("aria-placeholder"), "Steer this thread…");
assert.equal(modern.getAttribute("aria-label"), "Steer this thread…");
assert.equal(modern.dataset.i18nPlaceholder, "composer.placeholderRunning");
assert.equal(modern.dataset.i18nAria, "composer.placeholderRunning");
assert.equal(getComposerInputPlaceholder(modern), "Steer this thread…");

const plainInput = { tagName: "INPUT", dataset: { i18nPlaceholder: "project.filter" }, placeholder: "" };
const scope = {
  querySelectorAll(sel) {
    if (sel === "[data-i18n-placeholder]") return [modern, plainInput];
    if (sel === "[data-i18n-aria]") return [modern];
    return [];
  },
};
i18n.setLang("zh");
i18n.applyDomTranslations(scope);
assert.equal(modern.getAttribute("data-placeholder"), "引导当前线程…");
assert.equal(modern.getAttribute("aria-placeholder"), "引导当前线程…");
assert.equal(modern.getAttribute("aria-label"), "引导当前线程…");
assert.equal(plainInput.placeholder, i18n.t("project.filter"));
i18n.setLang("en");
i18n.applyDomTranslations(scope);
assert.equal(modern.getAttribute("data-placeholder"), "Steer this thread…");
assert.equal(modern.getAttribute("aria-placeholder"), "Steer this thread…");
assert.equal(modern.getAttribute("aria-label"), "Steer this thread…");

// 3. Non-pointer focus restoration preserves cached selection or places caret at end of draft.
const focusable = makeNode("div");
focusable.focus = () => { sandbox.document.activeElement = focusable; };
focusable.replaceChildren(makeNode("text", { data: "hello" }));
assert.deepEqual({ ...restoreComposerSelectionOnFocus(focusable) }, { start: 5, end: 5, direction: "none" });
setComposerInputValue(focusable, "");
focusable.replaceChildren(makeNode("text", { data: "hello" }));
assert.deepEqual({ ...restoreComposerSelectionOnFocus(focusable) }, { start: 5, end: 5, direction: "none" });
setComposerSelection(focusable, 0, 0, "none");
assert.deepEqual({ ...restoreComposerSelectionOnFocus(focusable) }, { start: 0, end: 0, direction: "none" });
setComposerSelection(focusable, 2, 4, "forward");
sandbox.document.activeElement = null;
noteComposerPointerFocus(focusable, { immediate: true });
assert.equal(consumeComposerPointerFocus(focusable), true);
assert.equal(consumeComposerPointerFocus(focusable), false);
focusComposerInput(focusable, { restoreSelection: true });
assert.deepEqual({ ...getComposerSelection(focusable) }, { start: 2, end: 4, direction: "forward" });
sandbox.document.activeElement = null;

// 4. DOM serialization & empty-state normalization across Chromium / Firefox / Safari node shapes.
const T = (data) => makeNode("text", { data });
const BR = () => makeNode("br");
const DIV = (...children) => makeNode("div", { children });

const editor = makeNode("div");
editor.replaceChildren(BR());
assert.equal(getComposerInputValue(editor), "");
assert.equal(normalizeEmptyComposerInput(editor), true);
assert.equal(editor.childNodes.length, 0);

editor.replaceChildren(DIV(BR()));
assert.equal(getComposerInputValue(editor), "");
assert.equal(normalizeEmptyComposerInput(editor), true);
assert.equal(editor.childNodes.length, 0);

editor.replaceChildren(BR(), BR());
assert.equal(getComposerInputValue(editor), "\n");
assert.equal(normalizeEmptyComposerInput(editor), false);

editor.replaceChildren(T("Hello"), BR());
assert.equal(getComposerInputValue(editor), "Hello");

editor.replaceChildren(T("Hello"), BR(), BR());
assert.equal(getComposerInputValue(editor), "Hello\n");

editor.replaceChildren(T("First"), DIV(T("Second")), DIV(T("Third")));
assert.equal(getComposerInputValue(editor), "First\nSecond\nThird");

editor.replaceChildren(T("a"), DIV(BR()), DIV(T("b")));
assert.equal(getComposerInputValue(editor), "a\n\nb");

editor.replaceChildren(T("a"), DIV(BR()), DIV(BR()));
assert.equal(getComposerInputValue(editor), "a\n\n");

editor.replaceChildren(DIV(BR()), DIV(T("a")));
assert.equal(getComposerInputValue(editor), "\na");

editor.replaceChildren(DIV(T("a")), T("b"));
assert.equal(getComposerInputValue(editor), "a\nb");

// 5. setComposerInputValue appends trailing <br> sentinel for trailing newlines and clears cleanly on "".
setComposerInputValue(editor, "Hello\n");
assert.equal(editor.childNodes.length, 2);
assert.equal(editor.childNodes[1].tagName, "BR");
assert.equal(getComposerInputValue(editor), "Hello\n");
setComposerInputValue(editor, "");
assert.equal(editor.childNodes.length, 0);
assert.equal(getComposerInputValue(editor), "");

// 6. Character offset <-> DOM position round-trip across multiline div structure.
const line1 = T("Alpha");
const line2Text = T("Beta");
const line2Div = DIV(line2Text);
const line3Div = DIV(BR());
editor.replaceChildren(line1, line2Div, line3Div);
assert.equal(getComposerInputValue(editor), "Alpha\nBeta\n");
assert.equal(domPositionToOffset(editor, line1, 0), 0);
assert.equal(domPositionToOffset(editor, line1, 5), 5);
assert.equal(domPositionToOffset(editor, line2Div, 0), 6);
assert.equal(domPositionToOffset(editor, line2Text, 2), 8);
assert.equal(domPositionToOffset(editor, line3Div, 0), 11);
const checkPos = (offset, expectedNode, expectedOffset) => {
  const pos = offsetToDomPosition(editor, offset);
  assert.equal(pos.node, expectedNode);
  assert.equal(pos.offset, expectedOffset);
};
checkPos(0, line1, 0);
checkPos(5, line1, 5);
checkPos(6, line2Text, 0);
checkPos(8, line2Text, 2);
checkPos(11, line3Div, 0);

// 7. Clipboard plain-text extraction prefers text/plain and strips HTML fallback safely.
assert.equal(
  extractClipboardPlainText({
    getData(type) {
      if (type === "text/plain") return "Line 1\r\nLine 2";
      if (type === "text/html") return "<b>Ignored</b>";
      return "";
    },
  }),
  "Line 1\nLine 2"
);
assert.equal(
  extractClipboardPlainText({
    getData(type) {
      if (type === "text/html") return "<b>Bold</b><br><i>Italic</i>";
      return "";
    },
  }),
  "Bold\nItalic"
);
""")

    def test_swr_boot_snapshot_sanitization_deeplink_and_user_mismatch(self) -> None:
        i18n_src = (APP_ROOT / "static" / "i18n.js").read_text(encoding="utf-8")
        for needle in (
            '"boot.revalidateFailedToast":',
            '"boot.staleIndicator":',
            '"当前显示缓存工作区 — 同步失败：{msg}"',
            '"当前显示缓存数据 — 等待服务端同步"',
        ):
            self.assertIn(needle, i18n_src)

        script = r"""
const fs = require("fs");
const vm = require("vm");
const assert = require("assert");

const appSrc = fs.readFileSync(process.argv[1], "utf8");

function extractFn(name) {
  const marker = `\n  function ${name}(`;
  const start = appSrc.indexOf(marker);
  if (start < 0) throw new Error("Missing function " + name);
  const fnStart = start + 3;
  let i = fnStart + `function ${name}(`.length;
  let parenDepth = 1;
  let quote = "";
  let escaped = false;
  for (; i < appSrc.length && parenDepth > 0; i++) {
    const ch = appSrc[i];
    if (quote) {
      if (escaped) escaped = false;
      else if (ch === "\\") escaped = true;
      else if (ch === quote) quote = "";
      continue;
    }
    if (ch === "'" || ch === '"' || ch === "`") { quote = ch; continue; }
    if (ch === "(") parenDepth++;
    else if (ch === ")") parenDepth--;
  }
  const bodyOpen = appSrc.indexOf("{", i);
  if (bodyOpen < 0) throw new Error("Missing function body for " + name);
  i = bodyOpen + 1;
  let depth = 1;
  for (; i < appSrc.length && depth > 0; i++) {
    const ch = appSrc[i];
    if (quote) {
      if (escaped) escaped = false;
      else if (ch === "\\") escaped = true;
      else if (ch === quote) quote = "";
      continue;
    }
    if (ch === "'" || ch === '"' || ch === "`") { quote = ch; continue; }
    if (ch === "{") depth++;
    else if (ch === "}") depth--;
  }
  return appSrc.slice(fnStart, i);
}

const helpers = [
  "isThreadRunning",
  "pendingUserRequest",
  "needsUserInput",
  "readLocal",
  "writeLocal",
  "sanitizeCachedThreadMessages",
  "readThreadCache",
  "cacheThreadMessages",
  "sanitizeBootSnapshotProject",
  "sanitizeBootSnapshotThreadStatus",
  "sanitizeBootSnapshotThread",
  "defaultCoordinator",
  "ownerCoordinator",
  "buildBootSnapshot",
  "serializeBootSnapshot",
  "readBootSnapshot",
  "hasBootUserMismatch",
  "resolveBootSnapshotHydration",
  "clearBootSnapshot",
  "clearAllThreadMessageCaches",
  "clearUserScopedCaches",
  "reconcileThreadSnapshots",
];

const constLines = [
  ...appSrc.match(/^  const CACHE_[^\n]+;/gm),
  ...appSrc.match(/^  const BOOT_[^\n]+;/gm),
  ...appSrc.match(/^  const PROJECT_COLORS_STORAGE_KEY = [^\n]+;/gm),
  ...appSrc.match(/^  const SUMMARY_REVALIDATED = [^\n]+;/gm),
];

const code = [
  ...constLines,
  "let bootSnapshotSaveTimer = null;",
  ...helpers.map(extractFn),
  `module.exports = { ${helpers.join(", ")}, BOOT_SNAPSHOT_KEY, BOOT_SNAPSHOT_MAX_BYTES, BOOT_SNAPSHOT_MAX_AGE_MS, BOOT_CACHED_THREAD, CACHE_PREFIX, PROJECT_COLORS_STORAGE_KEY };`,
].join("\n\n");

const storage = new Map();
const localStorage = {
  get length() { return storage.size; },
  key: (idx) => Array.from(storage.keys())[idx],
  getItem: (k) => storage.get(k) ?? null,
  setItem: (k, v) => storage.set(k, String(v)),
  removeItem: (k) => storage.delete(k),
};
const state = {
  user: "alice",
  projects: [],
  threads: [],
  activeProjectId: null,
  activeProject: null,
  activeProjectIsGit: false,
  messagesByThread: {},
  loadedThreads: new Set(),
  cacheReads: new Map(),
  queueByThread: {},
  readDividerByThread: {},
  memory: [],
  library: [],
  memoryProjectId: null,
  libraryProjectId: null,
  recentThreads: [],
  bootHydratedFromSnapshot: true,
  bootSnapshotUser: "alice",
  bootSnapshotProjectId: "p1",
  bootHydratedHadActiveWorker: false,
  bootHydratedImplicitWorkerId: null,
  bootNeedsResync: false,
};
const projectSnapshotCache = new Map([["p1", { project: { id: "p1" } }]]);
const projectSnapshotInFlight = new Map([["p1", Promise.resolve()]]);
const forgotten = [];
let resetCalled = 0;

const mod = { exports: {} };
vm.runInNewContext(code, {
  module: mod,
  localStorage,
  state,
  TextEncoder,
  clearTimeout,
  projectSnapshotCache,
  projectSnapshotInFlight,
  conversationPanes: { coordinator: {}, worker: {} },
  forgetThread: (id) => forgotten.push(id),
  resetProjectSwitchUi: () => { resetCalled++; },
  applyActiveProjectAccent: () => {},
  layoutConversations: () => {},
  renderProjectPicker: () => {},
  renderSidebarThreads: () => {},
  renderChatHeader: () => {},
});
const fns = mod.exports;

// 1. Snapshot serialization & read-time sanitization strip volatile live fields.
const now = 1_800_000_000_000;
const serialized = fns.serializeBootSnapshot({
  savedAt: now,
  user: "alice",
  projects: [
    {
      id: "p1",
      name: "Alpha",
      theme_color: "#2563eb",
      pinned: true,
      coordinator_driver: "claude",
      coordinator_model: "sonnet",
      coordinator_effort: "high",
      worker_driver: "codex",
      worker_model: "gpt-5.4",
      worker_effort: "high",
      approval_mode: "standard",
      workspace_path: "/tmp/alpha",
      updated_at: "2026-11-29T10:00:00Z",
      running_count: 3,
      needs_input_count: 2,
    },
    { id: "p2", name: "Beta", workspace_path: "/tmp/beta", updated_at: "2026-11-29T09:00:00Z" },
  ],
  activeProjectId: "p1",
  activeProjectIsGit: true,
  activeThreadId: "thr_coord1",
  activeWorkerId: "thr_work1",
  threads: [
    {
      id: "thr_coord1",
      project_id: "p1",
      parent_thread_id: null,
      role: "coordinator",
      title: "Coordinator",
      status: "running",
      is_running: true,
      active: true,
      pending_request: { id: "req_1", owner: "user", status: "pending", kind: "authorization" },
      queue: [{ id: "q1", content: "stale queued" }],
      plan: { updated_at: "2026-11-29T10:00:00Z", steps: [{ title: "Run", status: "in_progress" }] },
      driver: "claude",
      model: "sonnet",
      effort: "high",
      updated_at: "2026-11-29T10:00:00Z",
      unread_count: 2,
    },
    {
      id: "thr_work1",
      project_id: "p1",
      parent_thread_id: "thr_coord1",
      role: "worker",
      title: "Fix cache",
      status: "waiting_user",
      is_running: true,
      pending_request: { id: "req_2", owner: "user", status: "pending", kind: "question", question: "Old?" },
      driver: "claude",
      model: "claude-sonnet",
      branch_name: "feat/cache",
      base_branch: "main",
      updated_at: "2026-11-29T09:55:00Z",
      unread_count: 1,
    },
    {
      id: "thr_work2",
      project_id: "p1",
      parent_thread_id: "thr_coord1",
      role: "worker",
      title: "Old done",
      status: "resolved",
      updated_at: "2026-11-29T08:00:00Z",
      unread_count: 0,
    },
    {
      id: "thr_other_proj",
      project_id: "p2",
      role: "coordinator",
      title: "Wrong project thread",
      status: "idle",
    },
  ],
  catalog: {
    drivers: [{ id: "claude", label: "Claude", available: true, models: [{ id: "sonnet", label: "Claude Sonnet 4.6" }] }],
    defaults: { driver: "claude" },
  },
});
assert.ok(serialized, "Valid snapshot must serialize");
assert.ok(Buffer.byteLength(serialized, "utf8") <= fns.BOOT_SNAPSHOT_MAX_BYTES);

const parsed = JSON.parse(serialized);
assert.equal(parsed.version, 1);
assert.equal(parsed.user, "alice");
assert.equal(parsed.catalog, undefined, "runtime choices require current server metadata");
assert.equal(parsed.projects[0].running_count, undefined);
assert.equal(parsed.projects[0].needs_input_count, undefined);
assert.equal(parsed.threads.length, 3, "Threads from other projects must be filtered out");
for (const t of parsed.threads) {
  assert.equal(t.is_running, undefined);
  assert.equal(t.pending_request, undefined);
  assert.equal(t.queue, undefined);
  assert.equal(t.plan, undefined);
  assert.equal(t.active, undefined);
  assert.equal(fns.isThreadRunning(t), false);
  assert.equal(fns.needsUserInput(t), false);
}
assert.equal(parsed.threads[0].status, "idle");
assert.equal(parsed.threads[1].status, "idle");
assert.equal(parsed.threads[2].status, "resolved");

// Even if raw volatile fields are injected directly into localStorage, readBootSnapshot MUST strip them.
storage.set(fns.BOOT_SNAPSHOT_KEY, JSON.stringify({
  version: 1,
  savedAt: now,
  user: "alice",
  projects: [{ id: "p1", name: "Alpha", running_count: 9, needs_input_count: 4 }],
  activeProjectId: "p1",
  activeThreadId: "thr_coord1",
  activeWorkerId: "thr_work1",
  threads: [
    { id: "thr_coord1", project_id: "p1", role: "coordinator", title: "Coordinator", status: "running", is_running: true, pending_request: { id: "r", owner: "user", status: "pending" } },
    { id: "thr_work1", project_id: "p1", role: "worker", title: "Worker", status: "waiting_user", is_running: true, pending_request: { id: "r2", owner: "user", status: "pending" } },
  ],
}));
const readBack = fns.readBootSnapshot(now + 1000);
assert.ok(readBack);
assert.equal(readBack.projects[0].running_count, undefined);
assert.equal(fns.isThreadRunning(readBack.threads[0]), false);
assert.equal(fns.needsUserInput(readBack.threads[0]), false);
assert.equal(fns.isThreadRunning(readBack.threads[1]), false);
assert.equal(fns.needsUserInput(readBack.threads[1]), false);

// Expired, version-mismatched, empty, or corrupt snapshots return null.
assert.equal(fns.readBootSnapshot(now + fns.BOOT_SNAPSHOT_MAX_AGE_MS + 1), null);
storage.set(fns.BOOT_SNAPSHOT_KEY, JSON.stringify({ ...parsed, version: 99 }));
assert.equal(fns.readBootSnapshot(now), null);
storage.set(fns.BOOT_SNAPSHOT_KEY, JSON.stringify({ ...parsed, projects: [] }));
assert.equal(fns.readBootSnapshot(now), null);
storage.set(fns.BOOT_SNAPSHOT_KEY, "{broken json");
assert.equal(fns.readBootSnapshot(now), null);

// Size-cap enforcement: huge snapshot trims down cleanly to <= 64 KiB.
const manyThreads = [
  { id: "thr_coord1", project_id: "p1", role: "coordinator", title: "Coordinator", status: "idle" },
  { id: "thr_work1", project_id: "p1", role: "worker", title: "Active worker", status: "done" },
  ...Array.from({ length: 450 }, (_, i) => ({
    id: `thr_bulk_${i}`,
    project_id: "p1",
    role: "worker",
    title: `Worker thread with long descriptive title #${i} `.repeat(3),
    status: i % 2 === 0 ? "resolved" : "done",
    branch_name: `feat/very-long-branch-name-for-size-cap-testing-${i}`,
    base_branch: "main",
    updated_at: "2026-11-29T08:00:00Z",
  })),
];
const bounded = fns.serializeBootSnapshot({
  savedAt: now,
  user: "alice",
  projects: [{ id: "p1", name: "Alpha" }],
  activeProjectId: "p1",
  activeThreadId: "thr_coord1",
  activeWorkerId: "thr_work1",
  threads: manyThreads,
  catalog: { drivers: [{ id: "agy", label: "Agy", models: [{ id: "m1", label: "M1" }] }] },
});
assert.ok(bounded, "Oversized thread list must trim rather than fail");
assert.ok(Buffer.byteLength(bounded, "utf8") <= fns.BOOT_SNAPSHOT_MAX_BYTES);
const boundedObj = JSON.parse(bounded);
assert.ok(boundedObj.threads.some((t) => t.id === "thr_coord1"));
assert.ok(boundedObj.threads.some((t) => t.id === "thr_work1"));

// 2. Thread message cache strips streaming & optimistic placeholders on write AND read.
fns.cacheThreadMessages("thr_coord1", [
  { id: "m1", role: "user", content: "hi", status: "done" },
  { id: "m2", role: "assistant", content: "working...", status: "streaming", tool_calls: [{ name: "bash", status: "running", output: "out" }] },
  { id: "opt_1", role: "user", content: "pending", _optimistic: true },
]);
assert.deepEqual(fns.readThreadCache("thr_coord1").messages.map((m) => m.id), ["m1"]);

storage.set(fns.CACHE_PREFIX + "thr_coord1", JSON.stringify({
  savedAt: now,
  messages: [
    { id: "m1", role: "assistant", content: "finished", status: "done", tool_calls: [{ name: "bash", status: "running", output: "ok" }] },
    { id: "m_stale_stream", role: "assistant", content: "phantom spinner", status: "streaming" },
  ],
}));
const sanitizedRead = fns.readThreadCache("thr_coord1");
assert.deepEqual(sanitizedRead.messages.map((m) => m.id), ["m1"]);
assert.equal(sanitizedRead.messages[0].tool_calls[0].status, "done");

// 3. URL deep-link precedence: never flash wrong cached project or thread.
assert.equal(
  fns.resolveBootSnapshotHydration(readBack, { attentionProject: "p2", isDesktop: true }).mode,
  "none",
  "?project= differing from snapshot must not hydrate wrong project"
);
assert.equal(
  fns.resolveBootSnapshotHydration(readBack, { hashThreadId: "thr_unknown_other", isDesktop: true }).mode,
  "none",
  "#thread= differing from snapshot must not flash wrong thread"
);
assert.equal(
  fns.resolveBootSnapshotHydration({ ...readBack, activeWorkerId: null }, { hashThreadId: "thr_work1", isDesktop: true }).mode,
  "none",
  "#thread= pointing to non-open thread must not flash activeThreadId"
);
assert.equal(
  fns.resolveBootSnapshotHydration(readBack, { historyProjectId: "p2", isDesktop: true }).mode,
  "none"
);
assert.equal(
  fns.resolveBootSnapshotHydration(readBack, { lastPidPref: "p2", isDesktop: true }).mode,
  "none"
);
assert.deepEqual(
  fns.resolveBootSnapshotHydration(readBack, { isDesktop: true }),
  { mode: "full", projectId: "p1", threadId: "thr_coord1", workerId: "thr_work1" }
);
assert.deepEqual(
  fns.resolveBootSnapshotHydration(readBack, { hashThreadId: "thr_coord1", isDesktop: false }),
  { mode: "full", projectId: "p1", threadId: "thr_coord1", workerId: null }
);
// A closed pane in this history entry takes precedence over an older open boot snapshot.
assert.equal(fns.resolveBootSnapshotHydration(readBack, {
  hashThreadId: "thr_coord1", historyProjectId: "p1", historyWorkerId: null, isDesktop: true,
}).workerId, null);
assert.equal(fns.resolveBootSnapshotHydration(readBack, {
  historyProjectId: "p1", historyWorkerId: null, isDesktop: true,
}).workerId, "thr_work1");
// Desktop split reload where worker was focused while URL hash remained on coordinator.
const splitWorkerFocused = { ...readBack, activeThreadId: "thr_work1", activeWorkerId: "thr_work1" };
assert.deepEqual(
  fns.resolveBootSnapshotHydration(splitWorkerFocused, { hashThreadId: "thr_coord1", isDesktop: true }),
  { mode: "full", projectId: "p1", threadId: "thr_coord1", workerId: "thr_work1" }
);

// A second coordinator can only restore its own workers. An old history entry and
// an oversized snapshot may both have been written before a worker was adopted.
const peer = { ...readBack.threads[0], id: "thr_peer", is_default: false };
const peerWorker = { ...readBack.threads[1], id: "thr_peerworker", parent_thread_id: peer.id };
const peerSnapshot = { ...readBack, activeThreadId: peer.id, threads: [...readBack.threads, peer, peerWorker] };
assert.equal(fns.resolveBootSnapshotHydration(peerSnapshot, { isDesktop: true }).workerId, null);
assert.equal(fns.resolveBootSnapshotHydration({ ...peerSnapshot, activeWorkerId: peerWorker.id }, {
  isDesktop: true, historyProjectId: "p1", historyWorkerId: "thr_work1",
}).workerId, null);
assert.equal(fns.resolveBootSnapshotHydration({ ...peerSnapshot, activeWorkerId: peerWorker.id }, {
  isDesktop: true,
}).workerId, peerWorker.id);
const trimmedPeer = JSON.parse(fns.serializeBootSnapshot({
  ...peerSnapshot, activeThreadId: peerWorker.id, activeWorkerId: peerWorker.id,
  threads: [...manyThreads, peer, peerWorker],
}));
assert.ok(trimmedPeer.threads.some(t => t.id === peer.id && t.is_default === false));
assert.ok(trimmedPeer.threads.some(t => t.id === "thr_coord1" && t.is_default === true));

// 4. User mismatch detection and full user-scoped cache wipe (preserving UI theme pref).
assert.equal(fns.hasBootUserMismatch("alice", "alice"), false);
assert.equal(fns.hasBootUserMismatch("", "bob"), false);
assert.equal(fns.hasBootUserMismatch("alice", "bob"), true);

storage.set(fns.BOOT_SNAPSHOT_KEY, serialized);
storage.set(fns.CACHE_PREFIX + "thr_coord1", '{"savedAt":1,"messages":[]}');
storage.set("terrace_last_chat_id", "chat_example");
storage.set("terrace_last_pid", "p1");
storage.set("terrace_last_tid_p1", "thr_coord1");
storage.set("terrace_last_worker_tid_p1", "thr_work1");
storage.set(fns.PROJECT_COLORS_STORAGE_KEY, '{"p1":"#2563eb"}');
storage.set("terrace_theme", "dark");
state.projects = [{ id: "p1", name: "Alpha" }];
state.activeProjectId = "p1";
state.activeProject = state.projects[0];
state.threads = [{ id: "thr_coord1", project_id: "p1", role: "coordinator" }];

state.svp = { project_id: "p1", thread_id: "thr_coord1", preview: { messages: [] } };
fns.clearUserScopedCaches({ keepProjects: false });
assert.equal(state.svp, null);
assert.equal(storage.has(fns.BOOT_SNAPSHOT_KEY), false);
assert.equal(storage.has(fns.CACHE_PREFIX + "thr_coord1"), false);
assert.equal(storage.has("terrace_last_chat_id"), false);
assert.equal(storage.has("terrace_last_pid"), false);
assert.equal(storage.has("terrace_last_tid_p1"), false);
assert.equal(storage.has("terrace_last_worker_tid_p1"), false);
assert.equal(storage.has(fns.PROJECT_COLORS_STORAGE_KEY), false);
assert.equal(storage.get("terrace_theme"), "dark", "Non-user UI preference should survive user switch");
assert.equal(state.activeProjectId, null);
assert.equal(state.projects.length, 0);
assert.equal(projectSnapshotCache.size, 0);
assert.deepEqual(forgotten, ["thr_coord1"]);
assert.equal(resetCalled, 1);

// 5. Reconcile replaces boot-cached threads unconditionally even after a WS thread.read mutation.
const bootCached = { id: "thr_c", project_id: "p1", role: "coordinator", status: "idle", updated_at: "2026-11-29T10:00:00Z" };
bootCached[fns.BOOT_CACHED_THREAD] = true;
const bootMap = new Map([["thr_c", bootCached]]);
// Simulate live WS thread.read cloning the boot-cached thread before summary arrives.
const readCloned = { ...bootCached, last_read_message_id: "m5", unread_count: 0, read_watermark_set: true, read_watermark_manual: false };
state.threads = [readCloned];
const serverSnapshot = {
  id: "thr_c",
  project_id: "p1",
  role: "coordinator",
  status: "running",
  is_running: true,
  pending_request: { id: "req_live", owner: "user", status: "pending" },
  updated_at: "2026-11-29T10:00:00Z",
  unread_count: 1,
};
const reconciled = fns.reconcileThreadSnapshots([serverSnapshot], bootMap, true);
assert.equal(reconciled.length, 1);
assert.equal(reconciled[0].status, "running");
assert.equal(reconciled[0].is_running, true);
assert.equal(reconciled[0].pending_request.id, "req_live");
assert.equal(reconciled[0].last_read_message_id, "m5");
assert.equal(reconciled[0].unread_count, 0);

console.log("SWR_BOOT_SNAPSHOT_OK");
"""
        res = subprocess.run(
            ["node", "-e", script, str(app_bundle_path())],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
        self.assertIn("SWR_BOOT_SNAPSHOT_OK", res.stdout)

    def test_incremental_message_append_tail_patch_and_full_render_fallbacks(self) -> None:
        self.run_frontend_node(r"""
function makeNode(tag = "div") {
  const classes = new Set();
  const attrs = new Map();
  let _innerHTML = "";
  const node = {
    tagName: tag.toUpperCase(),
    isFragment: tag === "fragment",
    parentElement: null,
    value: "",
    textContent: "",
    title: "",
    disabled: false,
    hidden: false,
    scrollTop: 0,
    scrollHeight: 100,
    clientHeight: 100,
    offsetWidth: 400,
    replaceChildrenCalls: 0,
    scrollToCalls: [],
    style: { setProperty() {}, removeProperty() {}, height: "", width: "", overflowY: "" },
    dataset: {},
    children: [],
    get innerHTML() { return _innerHTML; },
    set innerHTML(v) {
      _innerHTML = String(v);
      node.children = [];
    },
    get className() { return [...classes].join(" "); },
    set className(v) {
      classes.clear();
      for (const c of String(v || "").split(/\s+/).filter(Boolean)) classes.add(c);
    },
    classList: {
      add(...xs) { xs.forEach((x) => classes.add(x)); },
      remove(...xs) { xs.forEach((x) => classes.delete(x)); },
      toggle(x, force) {
        if (force === undefined) {
          if (classes.has(x)) { classes.delete(x); return false; }
          classes.add(x); return true;
        }
        if (force) classes.add(x); else classes.delete(x);
        return Boolean(force);
      },
      contains(x) { return classes.has(x); },
    },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.get(k) ?? null; },
    removeAttribute(k) { attrs.delete(k); },
    appendChild(child) {
      if (child && child.isFragment) {
        const items = child.children.splice(0);
        for (const item of items) node.appendChild(item);
        return child;
      }
      if (child.parentElement) {
        const i = child.parentElement.children.indexOf(child);
        if (i >= 0) child.parentElement.children.splice(i, 1);
      }
      child.parentElement = node;
      node.children.push(child);
      return child;
    },
    insertBefore(child, ref) {
      if (child.parentElement) {
        const i = child.parentElement.children.indexOf(child);
        if (i >= 0) child.parentElement.children.splice(i, 1);
      }
      const refIdx = ref ? node.children.indexOf(ref) : -1;
      child.parentElement = node;
      if (refIdx >= 0) node.children.splice(refIdx, 0, child);
      else node.children.push(child);
      return child;
    },
    append(...xs) { xs.forEach((x) => node.appendChild(x)); },
    prepend(...xs) {
      for (let i = xs.length - 1; i >= 0; i--) {
        const x = xs[i];
        x.parentElement = node;
        node.children.unshift(x);
      }
    },
    remove() {
      if (!node.parentElement) return;
      const i = node.parentElement.children.indexOf(node);
      if (i >= 0) node.parentElement.children.splice(i, 1);
      node.parentElement = null;
    },
    replaceWith(next) {
      if (!node.parentElement) return;
      const parent = node.parentElement;
      const i = parent.children.indexOf(node);
      if (i >= 0) {
        next.parentElement = parent;
        parent.children.splice(i, 1, next);
        node.parentElement = null;
      }
    },
    replaceChildren(...xs) {
      node.replaceChildrenCalls++;
      for (const old of node.children) old.parentElement = null;
      node.children = [];
      for (const x of xs) node.appendChild(x);
    },
    querySelector(sel) {
      if (sel === ".unread-divider") {
        return node.children.find((c) => c.classList.contains("unread-divider")) || null;
      }
      if (sel === "button") return makeNode("button");
      return null;
    },
    querySelectorAll: () => [],
    contains(target) {
      let cur = target;
      while (cur) {
        if (cur === node) return true;
        cur = cur.parentElement;
      }
      return false;
    },
    closest: () => null,
    focus() {},
    scrollTo(opts) {
      node.scrollToCalls.push(opts);
    },
    addEventListener() {},
    getBoundingClientRect: () => ({ top: 0, bottom: 100, left: 0, right: 400, width: 400, height: 100 }),
  };
  return node;
}

const byId = new Map();
sandbox.document.getElementById = (id) => {
  if (!byId.has(id)) byId.set(id, makeNode());
  return byId.get(id);
};
sandbox.document.createElement = (tag) => makeNode(tag);
sandbox.document.createDocumentFragment = () => makeNode("fragment");
sandbox.document.hidden = false;
sandbox.document.visibilityState = "visible";
let reducedMotion = false;
sandbox.window.matchMedia = () => ({ matches: reducedMotion });

const paneEls = new Map();
const paneEl = (id) => {
  if (!paneEls.has(id)) paneEls.set(id, makeNode());
  return paneEls.get(id);
};
const box = paneEl("messages-container");
const list = paneEl("message-list");
const scrollBtn = paneEl("btn-scroll-bottom");
scrollBtn.classList.add("hidden");
paneEl("worker-plan").classList.add("hidden");
// Dynamic scrollHeight so appending messages grows overflow realistically.
Object.defineProperty(box, "scrollHeight", {
  configurable: true,
  get() { return Math.max(100, list.children.length * 160); },
});
box.clientHeight = 200;

const t1 = {
  id: "thr_inc",
  project_id: "proj_1",
  role: "coordinator",
  status: "idle",
  driver: "claude",
  model: "sonnet",
  created_at: "2026-11-29T10:00:00Z",
};
t1[BOOT_CACHED_THREAD] = true;
const t2 = {
  id: "thr_other",
  project_id: "proj_1",
  role: "worker",
  status: "idle",
  last_read_message_id: "o1",
  driver: "claude",
  model: "sonnet",
};

state.activeProjectId = "proj_1";
state.activeProject = { id: "proj_1", name: "Alpha" };
state.projects = [state.activeProject];
state.threads = [t1, t2];
state.messagesByThread[t1.id] = [
  { id: "m1", thread_id: t1.id, role: "user", content: "First prompt", status: "done", created_at: "2026-11-29T10:00:00Z" },
  { id: "m2", thread_id: t1.id, role: "assistant", content: "First reply", status: "done", created_at: "2026-11-29T10:01:00Z" },
];
state.messagesByThread[t2.id] = [
  { id: "o1", thread_id: t2.id, role: "assistant", content: "Other thread message", status: "done", created_at: "2026-11-29T10:01:00Z" },
];

const pane = {
  name: "coordinator",
  root: makeNode("section"),
  activeThreadId: t1.id,
  elements: paneEls,
  el: paneEl,
  stickToBottom: true,
  lastMessageScrollTop: 0,
  messageScrollInputUntil: 0,
  messageJumpTarget: null,
  messageJumpKind: "bottom",
  messageJumpTimer: null,
  selectSeq: 0,
  readVisit: { ready: false },
  pendingMessageSend: null,
  lastRenderedSignature: "",
  scrollByThread: new Map(),
};
pane.root.hidden = false;
conversationPanes.coordinator = pane;
conversationPanes.worker = {
  name: "worker",
  root: makeNode("section"),
  activeThreadId: null,
  elements: new Map(),
  el: () => makeNode(),
  stickToBottom: true,
  lastMessageScrollTop: 0,
  messageScrollInputUntil: 0,
  messageJumpTarget: null,
  messageJumpKind: "bottom",
  messageJumpTimer: null,
  selectSeq: 0,
  readVisit: { ready: false },
  pendingMessageSend: null,
  lastRenderedSignature: "",
  scrollByThread: new Map(),
};
conversationPanes.worker.root.hidden = true;

// 1. Initial boot-cached render mounts [m1, m2].
let outcome = renderMessages(pane);
assert.equal(outcome.incremental, false);
assert.equal(list.children.length, 2);
const el1 = list.children[0];
const el2 = list.children[1];
el1.__persistedNode = true;
el2.__persistedNode = true;
const initialReplaceCalls = list.replaceChildrenCalls;
assert.equal(box.scrollTop, box.scrollHeight);

// 2. SWR boot revalidation replaces BOOT_CACHED_THREAD with live thread (with last_read_message_id string & status: running)
//    AND appends [m3, m4]: earlier nodes MUST keep exact object identity (===) and smooth-scroll down!
state.threads[0] = {
  id: "thr_inc",
  project_id: "proj_1",
  role: "coordinator",
  status: "running",
  last_read_message_id: "m2",
  driver: "claude",
  model: "sonnet",
};
state.messagesByThread[t1.id].push(
  { id: "m3", thread_id: t1.id, role: "user", content: "Second prompt", status: "done", created_at: "2026-11-29T10:02:00Z" },
  { id: "m4", thread_id: t1.id, role: "assistant", content: "Streaming...", status: "streaming", created_at: "2026-11-29T10:03:00Z" }
);
box.scrollTop = maxMessageScrollTop({ scrollHeight: 320, clientHeight: 200 }); // 120 (pre-append bottom)
pane.lastMessageScrollTop = box.scrollTop;
box.scrollToCalls = [];
outcome = renderMessages(pane, true, { smoothArrival: true });
assert.equal(outcome.incremental, true);
assert.equal(outcome.appendedCount, 2);
assert.equal(outcome.patchedTail, false);
assert.equal(list.replaceChildrenCalls, initialReplaceCalls, "incremental append must NOT call replaceChildren");
assert.equal(list.children.length, 4);
assert.strictEqual(list.children[0], el1, "m1 DOM node identity must be preserved");
assert.strictEqual(list.children[1], el2, "m2 DOM node identity must be preserved");
assert.equal(list.children[0].__persistedNode, true);
assert.equal(list.children[1].__persistedNode, true);
assert.equal(list.children[2].classList.contains("msg-arrival-enter"), true);
assert.equal(list.children[3].classList.contains("msg-arrival-enter"), true);
assert.equal(box.scrollToCalls.length, 1);
assert.equal(box.scrollToCalls[0].behavior, "smooth");
assert.equal(box.scrollToCalls[0].top, maxMessageScrollTop(box));
assert.equal(pane.stickToBottom, true);
assert.equal(scrollBtn.classList.contains("hidden"), true);

// 2b. Intermediate scroll events during smooth animation must NEVER flip stickToBottom or show Jump-to-Bottom!
for (const midTop of [180, 290, 390]) {
  box.scrollTop = midTop;
  handleMessageScroll(pane, box, true);
  assert.equal(pane.stickToBottom, true, `stickToBottom must remain true at midTop=${midTop}`);
  assert.equal(scrollBtn.classList.contains("hidden"), true, "Jump-to-Bottom button must not flash mid-scroll");
}
// Reaching target clears jump target and keeps stickToBottom true.
box.scrollTop = maxMessageScrollTop(box);
handleMessageScroll(pane, box, true);
assert.equal(pane.messageJumpTarget, null);
assert.equal(pane.stickToBottom, true);

// 3. Streaming -> done tail patch on m4: m1, m2, m3 MUST remain untouched (===), ONLY m4 replaced in place!
const el3 = list.children[2];
const el4Streaming = list.children[3];
el3.__persistedNode = true;
state.messagesByThread[t1.id][3] = {
  id: "m4",
  thread_id: t1.id,
  role: "assistant",
  content: "Settled final reply",
  status: "done",
  worked_ms: 1400,
  created_at: "2026-11-29T10:03:00Z",
};
outcome = renderMessages(pane, true, { smoothArrival: true });
assert.equal(outcome.incremental, true);
assert.equal(outcome.patchedTail, true);
assert.equal(outcome.appendedCount, 0);
assert.equal(list.replaceChildrenCalls, initialReplaceCalls, "tail patch must NOT call replaceChildren");
assert.strictEqual(list.children[0], el1);
assert.strictEqual(list.children[1], el2);
assert.strictEqual(list.children[2], el3);
assert.notStrictEqual(list.children[3], el4Streaming, "settled m4 should be patched in place");

// 4. Simultaneous tail update (m4 metadata) + new trailing message (m5): m1..m3 preserved, m4 patched, m5 appended!
state.messagesByThread[t1.id][3] = { ...state.messagesByThread[t1.id][3], worked_ms: 1900 };
state.messagesByThread[t1.id].push({
  id: "m5",
  thread_id: t1.id,
  role: "user",
  content: "Another prompt",
  status: "done",
  created_at: "2026-11-29T10:04:00Z",
});
box.scrollToCalls = [];
reducedMotion = true;
outcome = renderMessages(pane, true, { smoothArrival: true });
assert.equal(outcome.incremental, true);
assert.equal(outcome.patchedTail, true);
assert.equal(outcome.appendedCount, 1);
assert.strictEqual(list.children[0], el1);
assert.strictEqual(list.children[1], el2);
assert.strictEqual(list.children[2], el3);
assert.equal(box.scrollToCalls.length, 0, "prefers-reduced-motion must skip smooth scroll");
assert.equal(list.children[4].classList.contains("msg-arrival-enter"), false, "prefers-reduced-motion must skip arrival animation");
reducedMotion = false;

// 5. Fallback to full replaceChildren when an earlier prefix message changes.
state.messagesByThread[t1.id][0] = { ...state.messagesByThread[t1.id][0], content: "Edited earlier prompt" };
outcome = renderMessages(pane, true, { smoothArrival: true });
assert.equal(outcome.incremental, false);
assert.equal(list.replaceChildrenCalls, initialReplaceCalls + 1);
assert.notStrictEqual(list.children[0], el1);

// 6. Fallback to full replaceChildren when a message is deleted.
const beforeDeleteCalls = list.replaceChildrenCalls;
state.messagesByThread[t1.id].splice(2, 1); // delete m3
outcome = renderMessages(pane, true, { smoothArrival: true });
assert.equal(outcome.incremental, false);
assert.equal(list.replaceChildrenCalls, beforeDeleteCalls + 1);
assert.equal(list.children.length, 4);

// 7. Fallback to full replaceChildren when switching threads.
const beforeSwitchCalls = list.replaceChildrenCalls;
pane.activeThreadId = t2.id;
outcome = renderMessages(pane);
assert.equal(outcome.incremental, false);
assert.equal(list.replaceChildrenCalls, beforeSwitchCalls + 1);
assert.equal(list.children.length, 1);
clearMessageJump(pane);
""")

    def test_live_sidebar_plan_queue_and_header_preserve_dom_on_unchanged_updates(self) -> None:
        self.run_frontend_node(r"""
function makeEl(tag = "div") {
  const classes = new Set();
  const attrs = new Map();
  let _innerHTML = "";
  const el = {
    tagName: tag.toUpperCase(),
    parentElement: null,
    innerHTMLWrites: 0,
    replaceChildrenCalls: 0,
    textContent: "",
    title: "",
    disabled: false,
    hidden: false,
    open: true,
    scrollTop: 0,
    value: "",
    style: { width: "", setProperty() {}, removeProperty() {} },
    dataset: {},
    children: [],
    get innerHTML() { return _innerHTML; },
    set innerHTML(v) {
      el.innerHTMLWrites++;
      _innerHTML = String(v);
    },
    get className() { return [...classes].join(" "); },
    set className(v) {
      classes.clear();
      for (const c of String(v || "").split(/\s+/).filter(Boolean)) classes.add(c);
    },
    classList: {
      add(...xs) { xs.forEach((x) => classes.add(x)); },
      remove(...xs) { xs.forEach((x) => classes.delete(x)); },
      toggle(x, force) {
        if (force === undefined) {
          if (classes.has(x)) { classes.delete(x); return false; }
          classes.add(x); return true;
        }
        if (force) classes.add(x); else classes.delete(x);
        return Boolean(force);
      },
      contains(x) { return classes.has(x); },
    },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.get(k) ?? null; },
    removeAttribute(k) { attrs.delete(k); },
    hasAttribute(k) { return attrs.has(k); },
    appendChild(child) {
      child.parentElement = el;
      el.children.push(child);
      return child;
    },
    insertBefore(child, ref) {
      const idx = el.children.indexOf(child);
      if (idx >= 0) el.children.splice(idx, 1);
      const refIdx = ref ? el.children.indexOf(ref) : -1;
      child.parentElement = el;
      if (refIdx >= 0) el.children.splice(refIdx, 0, child);
      else el.children.push(child);
      return child;
    },
    remove() {
      if (!el.parentElement) return;
      const i = el.parentElement.children.indexOf(el);
      if (i >= 0) el.parentElement.children.splice(i, 1);
      el.parentElement = null;
    },
    replaceChildren(...xs) {
      el.replaceChildrenCalls++;
      el.children = [];
      for (const x of xs) el.appendChild(x);
    },
    querySelector(sel) {
      if (sel === ".worker-plan-step-title") return el._titleEl || (el._titleEl = makeEl("div"));
      if (sel === ".worker-plan-step-status") return el._statusEl || (el._statusEl = makeEl("span"));
      if (sel === ".worker-plan-note") return el.children.find((c) => c.classList.contains("worker-plan-note")) || null;
      if (sel === ".worker-plan-step-icon") return el._iconEl || (el._iconEl = makeEl("svg"));
      return null;
    },
    querySelectorAll: () => [],
    contains: () => false,
    focus() {},
    addEventListener() {},
  };
  return el;
}

const byId = new Map();
sandbox.document.getElementById = (id) => {
  if (!byId.has(id)) byId.set(id, makeEl());
  return byId.get(id);
};
sandbox.document.createElement = (tag) => makeEl(tag);
sandbox.document.activeElement = null;

// 1. renderRecentThreads skips redundant innerHTML rebuilds when recent threads haven't changed.
state.projects = [{ id: "p1", name: "Alpha" }, { id: "p2", name: "Beta" }];
state.activeProjectId = "p1";
state.recentThreadsProjectId = "p1";
state.recentThreads = [
  { id: "r1", project_id: "p2", project_name: "Beta", role: "worker", title: "Task 1", status: "done", unread_count: 1, workspace_mode: "shared" },
];
const recentsSection = sandbox.document.getElementById("recents-section");
recentsSection.open = false;
const recentsList = sandbox.document.getElementById("recents-list");
renderRecentThreads();
assert.equal(recentsList.innerHTMLWrites, 1);
assert.equal(recentsSection.classList.contains("hidden"), false);
renderRecentThreads();
assert.equal(recentsList.innerHTMLWrites, 1, "unchanged recent threads must not rewrite innerHTML");
state.recentThreads[0] = { ...state.recentThreads[0], unread_count: 2 };
renderRecentThreads();
assert.equal(recentsList.innerHTMLWrites, 2, "changed unread_count must update recents list");

// Switching from p1 -> p2 keeps the collapsed recents bar visible until recents refresh excludes p2,
// preventing #resolved-section above it from jumping down and back up.
state.activeProjectId = "p2";
renderRecentThreads();
assert.equal(recentsSection.classList.contains("hidden"), false, "collapsed recents bar should not blink hidden mid-project-switch");
assert.equal(recentsList.children.length, 0, "stale items from active project must still be cleared");
// Once recents refresh completes for p2 with no other-project items, recents hides cleanly.
state.recentThreads = [];
state.recentThreadsProjectId = "p2";
renderRecentThreads();
assert.equal(recentsSection.classList.contains("hidden"), true);
state.activeProjectId = "p1";

// 2. renderWorkerPlan preserves <li> DOM node identity when step status or note changes.
const paneEls = new Map();
const paneEl = (id) => {
  if (!paneEls.has(id)) paneEls.set(id, makeEl());
  return paneEls.get(id);
};
const workerThread = {
  id: "w1",
  project_id: "p1",
  role: "worker",
  status: "running",
  title: "Worker",
  driver: "claude",
  model: "sonnet",
  repo: "main-repo",
  branch_name: "feat/smooth",
  workdir: "/tmp/wt",
  plan: {
    steps: [
      { id: "s1", title: "Inspect", status: "in_progress", note: "" },
      { id: "s2", title: "Verify", status: "pending", note: "" },
    ],
  },
};
state.activeProject = { id: "p1", name: "Alpha" };
state.projects = [state.activeProject];
state.threads = [workerThread];
state.queueByThread[workerThread.id] = [{ id: "q1", content: "Queued follow-up" }];
const pane = {
  name: "worker",
  root: makeEl("section"),
  activeThreadId: workerThread.id,
  elements: paneEls,
  el: paneEl,
};
conversationPanes.worker = pane;
conversationPanes.coordinator = { name: "coordinator", root: makeEl("section"), activeThreadId: null, elements: new Map(), el: () => makeEl() };

const stepsList = paneEl("worker-plan-steps");
renderWorkerPlan(pane, workerThread);
assert.equal(stepsList.children.length, 2);
const step1El = stepsList.children[0];
const step2El = stepsList.children[1];
step1El.__persistedStep = true;
step2El.__persistedStep = true;

// Progress step 1 -> done, step 2 -> in_progress with note: <li> DOM nodes MUST be reused (===)!
const updatedThread = {
  ...workerThread,
  plan: {
    steps: [
      { id: "s1", title: "Inspect", status: "done", note: "Checked" },
      { id: "s2", title: "Verify", status: "in_progress", note: "Running" },
    ],
  },
};
renderWorkerPlan(pane, updatedThread);
assert.strictEqual(stepsList.children[0], step1El, "step 1 <li> identity must survive plan update");
assert.strictEqual(stepsList.children[1], step2El, "step 2 <li> identity must survive plan update");
assert.equal(step1El.dataset.status, "done");
assert.equal(step2El.dataset.status, "in_progress");
assert.equal(step2El.getAttribute("aria-current"), "step");

// 3. renderComposerQueue skips rewriting tray.innerHTML on unchanged repeated calls.
const tray = paneEl("composer-queue");
renderComposerQueue(pane);
assert.equal(tray.innerHTMLWrites, 1);
renderComposerQueue(pane);
assert.equal(tray.innerHTMLWrites, 1, "unchanged composer queue must not rewrite innerHTML");
state.queueByThread[workerThread.id] = [
  { id: "q1", content: "Queued follow-up" },
  { id: "q2", content: "Second queued item" },
];
renderComposerQueue(pane);
assert.equal(tray.innerHTMLWrites, 2, "changed queue must re-render");

// A writable worker has no translated read-only label to invalidate the cached badges.
const anchor = makeEl();
anchor.after = node => { anchor.nextElementSibling = node; };
const writable = { role: "worker", access_mode: "write", effort: "high" };
for (const lang of ["en", "zh", "en"]) {
  i18n.setLang(lang);
  win.helpers.syncWorkerBadges(anchor, writable);
  const badges = anchor.nextElementSibling;
  assert.equal(badges.children[0].title, i18n.t("composer.effortLabel", { level: "high" }));
  const chip = badges.children[0];
  win.helpers.syncWorkerBadges(anchor, writable);
  assert.strictEqual(badges.children[0], chip, "unchanged effort should preserve the chip");
}
""")

    def test_composer_in_progress_uploads_preview_slot_transition_cancel_retry_and_send_guard(self) -> None:
        self.run_frontend_node(r"""
function makeEl(tag = "div") {
  const classes = new Set();
  const attrs = new Map();
  const listeners = new Map();
  let _innerHTML = "";
  const el = {
    tagName: tag.toUpperCase(),
    isFragment: tag === "fragment",
    value: "",
    textContent: "",
    title: "",
    disabled: false,
    hidden: false,
    scrollLeft: 0,
    scrollTop: 0,
    scrollHeight: 80,
    clientHeight: 80,
    offsetWidth: 400,
    style: { setProperty() {}, removeProperty() {}, height: "", overflowY: "" },
    dataset: {},
    children: [],
    get childElementCount() { return el.children.length; },
    get innerHTML() { return _innerHTML; },
    set innerHTML(v) {
      _innerHTML = String(v);
      el.children = [];
      el._buttons = new Map();
      if (_innerHTML.includes('class="att-chip-retry"')) {
        el._buttons.set(".att-chip-retry", makeEl("button"));
      }
      if (_innerHTML.includes('class="att-chip-rm"')) {
        el._buttons.set(".att-chip-rm", makeEl("button"));
      }
    },
    get className() { return [...classes].join(" "); },
    set className(v) {
      classes.clear();
      for (const c of String(v || "").split(/\s+/).filter(Boolean)) classes.add(c);
    },
    classList: {
      add(...xs) { xs.forEach((x) => classes.add(x)); },
      remove(...xs) { xs.forEach((x) => classes.delete(x)); },
      toggle(x, force) {
        if (force === undefined) {
          if (classes.has(x)) { classes.delete(x); return false; }
          classes.add(x); return true;
        }
        if (force) classes.add(x); else classes.delete(x);
        return Boolean(force);
      },
      contains(x) { return classes.has(x); },
    },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.get(k) ?? null; },
    removeAttribute(k) { attrs.delete(k); },
    appendChild(child) {
      if (child && child.isFragment) {
        const items = child.children.splice(0);
        for (const item of items) el.children.push(item);
        return child;
      }
      el.children.push(child);
      return child;
    },
    replaceChildren(...xs) {
      el.children = [];
      for (const item of xs) el.appendChild(item);
    },
    querySelector(sel) {
      if (el._buttons?.has(sel)) return el._buttons.get(sel);
      if (sel === "button") return el._buttons?.get(".att-chip-rm") || null;
      return null;
    },
    querySelectorAll: () => [],
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    dispatchClick() {
      for (const fn of listeners.get("click") || []) fn({ detail: 1, stopPropagation() {} });
    },
    focus() {},
  };
  return el;
}

const byId = new Map();
const getEl = (id) => {
  if (!byId.has(id)) byId.set(id, makeEl());
  return byId.get(id);
};
sandbox.document.getElementById = getEl;
sandbox.document.createElement = (tag) => makeEl(tag);
sandbox.document.createDocumentFragment = () => makeEl("fragment");
sandbox.document.hidden = false;

let blobSeq = 0;
const createdBlobs = [];
const revokedBlobs = [];
sandbox.URL = {
  createObjectURL(file) {
    const url = `blob:mock/${++blobSeq}/${file.name}`;
    createdBlobs.push(url);
    return url;
  },
  revokeObjectURL(url) {
    revokedBlobs.push(url);
  },
};

const toasts = [];
const toastBox = getEl("toast-container");
const origAppend = toastBox.appendChild.bind(toastBox);
toastBox.appendChild = (child) => {
  toasts.push(child.textContent);
  return origAppend(child);
};
const deletedUrls = [];
const deferredByName = new Map();
const abortedNames = [];

sandbox.fetch = (url, opts = {}) => {
  const rawName = decodeURIComponent(opts.headers?.["X-Filename"] || "");
  if (opts.method === "DELETE") {
    deletedUrls.push(String(url));
    return Promise.resolve({ ok: true, status: 200, json: async () => ({ ok: true }) });
  }
  return new Promise((resolve, reject) => {
    const onAbort = () => {
      abortedNames.push(rawName);
      const err = new Error("Aborted");
      err.name = "AbortError";
      reject(err);
    };
    if (opts.signal?.aborted) return onAbort();
    opts.signal?.addEventListener?.("abort", onAbort, { once: true });
    deferredByName.set(rawName, { resolve, reject, url: String(url), opts });
  });
};

const paneEls = new Map();
const paneEl = (id) => {
  if (!paneEls.has(id)) paneEls.set(id, makeEl("div"));
  return paneEls.get(id);
};
const pane = {
  root: { hidden: false, contains: () => false },
  activeThreadId: "thr_u1",
  el: paneEl,
  elements: paneEls,
};
conversationPanes.coordinator = pane;
conversationPanes.worker = { root: { hidden: true }, activeThreadId: null, el: () => makeEl() };
state.activeProjectId = "proj_u1";
state.threads = [{ id: "thr_u1", project_id: "proj_u1", role: "coordinator", status: "idle" }];
state.queueByThread.thr_u1 = [];

async function run() {
  const photoFile = { name: "photo.png", type: "image/png", size: 4096 };
  const docFile = { name: "spec.txt", type: "text/plain", size: 512 };
  const uploadPromise = stageChatFiles(pane, [photoFile, docFile]);

  const bar = paneEl("composer-attachments");
  const sendBtn = paneEl("btn-send");

  // 1. Immediately visible BEFORE HTTP resolves: local blob preview for photo + file chip for spec.txt.
  assert.equal(bar.classList.contains("hidden"), false, "composer attachment tray must unhide immediately");
  assert.equal(bar.children.length, 2, "both in-progress items must appear immediately");
  assert.equal(bar.children[0].classList.contains("att-chip-image"), true);
  assert.equal(bar.children[0].classList.contains("is-uploading"), true);
  assert.equal(bar.children[0].innerHTML.includes("blob:mock/1/photo.png"), true);
  assert.equal(bar.children[1].classList.contains("att-chip-file"), true);
  assert.equal(bar.children[1].classList.contains("is-uploading"), true);
  assert.equal(bar.children[1].innerHTML.includes("spec.txt"), true);
  assert.equal(state.uploadsInFlight.thr_u1, 2);
  assert.equal(sendBtn.disabled, true, "send button must disable while uploading");
  assert.equal(sendBtn.dataset.uploading, "1");

  // Sending while uploading must be blocked so in-flight files are never dropped.
  setComposerInputValue(paneEl("composer-input"), "Here are my files");
  assert.equal(await sendCurrentMessage(pane, "auto"), false);

  // 2. Resolve second file FIRST to verify exact visual slot order [photo(uploading), spec(uploaded)].
  deferredByName.get("spec.txt").resolve({
    ok: true,
    status: 200,
    json: async () => ({
      attachment: { id: "att_doc", filename: "spec.txt", mime_type: "text/plain", size_bytes: 512, is_image: false },
    }),
  });
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(bar.children.length, 2);
  assert.equal(bar.children[0].dataset.uploadStatus, "uploading");
  assert.equal(bar.children[1].dataset.attachmentId, "att_doc");
  assert.equal(state.uploadsInFlight.thr_u1, 1);
  assert.equal(sendBtn.disabled, true);

  // 3. Resolve photo -> exact slot 0 transitions to server attachment and revokes blob URL.
  deferredByName.get("photo.png").resolve({
    ok: true,
    status: 200,
    json: async () => ({
      attachment: { id: "att_img", filename: "photo.png", mime_type: "image/png", size_bytes: 4096, is_image: true },
    }),
  });
  await uploadPromise;
  assert.equal(bar.children.length, 2);
  assert.equal(bar.children[0].dataset.attachmentId, "att_img");
  assert.equal(bar.children[1].dataset.attachmentId, "att_doc");
  assert.equal(JSON.stringify(readDraftAttachments("thr_u1").map((a) => a.id)), JSON.stringify(["att_img", "att_doc"]));
  assert.equal(state.uploadsInFlight.thr_u1, undefined);
  assert.equal(sendBtn.disabled, false);
  assert.equal(sendBtn.dataset.uploading, undefined);
  assert.equal(JSON.stringify(revokedBlobs), JSON.stringify(["blob:mock/1/photo.png"]), "blob URL must be revoked cleanly");

  // 4. Error + Retry flow parses JSON detail cleanly and recovers in place.
  const badFile = { name: "huge.png", type: "image/png", size: 999999 };
  const failPromise = stageChatFiles(pane, [badFile]);
  assert.equal(bar.children.length, 3);
  assert.equal(bar.children[2].dataset.uploadStatus, "uploading");
  deferredByName.get("huge.png").resolve({
    ok: false,
    status: 413,
    text: async () => JSON.stringify({ detail: "File too large (max 25 MiB)" }),
  });
  await failPromise;
  assert.equal(bar.children.length, 3);
  assert.equal(bar.children[2].dataset.uploadStatus, "error");
  assert.equal(bar.children[2].classList.contains("is-upload-error"), true);
  assert.equal(toasts.at(-1).includes("File too large (max 25 MiB)"), true);
  assert.equal(toasts.at(-1).includes('{"detail"'), false, "raw JSON detail must not leak into toast");
  assert.equal(sendBtn.disabled, false, "failed upload must not permanently lock send");

  // Click retry on failed slot -> re-enters uploading state, then completes cleanly.
  bar.children[2].querySelector(".att-chip-retry").dispatchClick();
  assert.equal(bar.children[2].dataset.uploadStatus, "uploading");
  assert.equal(state.uploadsInFlight.thr_u1, 1);
  deferredByName.get("huge.png").resolve({
    ok: true,
    status: 200,
    json: async () => ({
      attachment: { id: "att_retry", filename: "huge.png", mime_type: "image/png", size_bytes: 999999, is_image: true },
    }),
  });
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(bar.children[2].dataset.attachmentId, "att_retry");
  assert.equal(revokedBlobs.includes("blob:mock/2/huge.png"), true);

  // 5. Cancel while uploading aborts fetch, removes chip, revokes blob URL, and unlocks send.
  const cancelFile = { name: "cancel-me.png", type: "image/png", size: 2048 };
  const cancelPromise = stageChatFiles(pane, [cancelFile]);
  assert.equal(bar.children.length, 4);
  assert.equal(bar.children[3].dataset.uploadStatus, "uploading");
  bar.children[3].querySelector(".att-chip-rm").dispatchClick();
  await cancelPromise;
  assert.equal(bar.children.length, 3);
  assert.equal(abortedNames.includes("cancel-me.png"), true);
  assert.equal(revokedBlobs.includes("blob:mock/3/cancel-me.png"), true);
  assert.equal(state.uploadsInFlight.thr_u1, undefined);
  assert.equal(sendBtn.disabled, false);

  // 6. Optimistic reconciliation & render signature cover attachment changes and coalesced steer attachments.
  const optSteerPhoto = {
    _optimistic: true, _steered: true, role: "user", content: "",
    attachments: [{ id: "att_2", filename: "b.png" }], _knownIds: new Set(),
  };
  const coalescedServer = {
    id: "msg_s1", role: "user", content: "Fix this",
    attachments: [{ id: "att_1", filename: "a.png" }, { id: "att_2", filename: "b.png" }],
  };
  assert.equal(optimisticMatchesServerMessage(optSteerPhoto, coalescedServer), true);

  const optCaptionA = {
    _optimistic: true, _steered: false, role: "user", content: "Look",
    attachments: [{ id: "att_1", filename: "a.png" }], _knownIds: new Set(),
  };
  const serverCaptionB = {
    id: "msg_s2", role: "user", content: "Look",
    attachments: [{ id: "att_2", filename: "b.png" }],
  };
  assert.equal(optimisticMatchesServerMessage(optCaptionA, serverCaptionB), false);

  const sig1 = messagesRenderSignature(pane, "thr_u1", [{ id: "m1", role: "user", content: "x", attachments: [{ id: "att_1", filename: "a.png", size_bytes: 10, is_image: true }] }]);
  const sig2 = messagesRenderSignature(pane, "thr_u1", [{ id: "m1", role: "user", content: "x", attachments: [{ id: "att_2", filename: "b.png", size_bytes: 10, is_image: true }] }]);
  assert.notEqual(sig1, sig2, "messagesRenderSignature must distinguish changed attachments of equal count");

  // 7. forgetThread revokes any remaining pending upload blob URLs cleanly.
  const orphanFile = { name: "orphan.png", type: "image/png", size: 1024 };
  void stageChatFiles(pane, [orphanFile]);
  forgetThread("thr_u1");
  assert.equal(revokedBlobs.includes("blob:mock/4/orphan.png"), true);
  assert.equal(state.uploadsInFlight.thr_u1, undefined);
  console.log("COMPOSER_UPLOAD_VISIBILITY_OK");
}

run().catch((err) => { console.error(err); process.exit(1); });
""")

    def test_recents_section_collapsed_by_default_and_persists_toggle(self) -> None:
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        recents_open_tag = html.split('<details id="recents-section"', 1)[1].split(">", 1)[0]
        self.assertNotRegex(recents_open_tag, r"\bopen\b", "recents-section must start collapsed in index.html")

        self.run_frontend_node(r"""
const store = new Map();
sandbox.localStorage = {
  getItem: (k) => (store.has(k) ? store.get(k) : null),
  setItem: (k, v) => { store.set(k, String(v)); },
  removeItem: (k) => { store.delete(k); },
};
win.addEventListener = () => {};
sandbox.document.addEventListener = () => {};

function makeControl() {
  const listeners = new Map();
  return {
    open: false,
    setAttribute() {},
    addEventListener(type, fn) {
      const list = listeners.get(type) || [];
      list.push(fn);
      listeners.set(type, list);
    },
    dispatch(type, event = {}) {
      for (const fn of listeners.get(type) || []) fn(event);
    },
  };
}

function wireFresh() {
  const byId = new Map();
  sandbox.document.getElementById = (id) => {
    if (!byId.has(id)) byId.set(id, makeControl());
    return byId.get(id);
  };
  wireSidebarEvents();
  return byId.get("recents-section");
}

// 1. Fresh load with no stored preference starts collapsed and does not write a preference on boot.
let recents = wireFresh();
assert.equal(recents.open, false);
assert.equal(store.get("terrace_recents_open"), undefined);

// 2. Explicit user expand persists "1" and restores open on subsequent load.
recents.open = true;
recents.dispatch("toggle");
assert.equal(store.get("terrace_recents_open"), "1");
recents = wireFresh();
assert.equal(recents.open, true);

// 3. Explicit user collapse persists "0" and restores collapsed on subsequent load.
recents.open = false;
recents.dispatch("toggle");
assert.equal(store.get("terrace_recents_open"), "0");
recents = wireFresh();
assert.equal(recents.open, false);

// 4. Legacy preference key/values ("true" / "1") still honor explicit expand preference.
store.clear();
store.set("agy_projects_recents_open", "true");
recents = wireFresh();
assert.equal(recents.open, true);
""")

    def run_history_node(self, checks: str) -> None:
        self.run_frontend_node(r"""
function makeNode(tag = "div") {
  const classes = new Set();
  const attrs = new Map();
  let _innerHTML = "";
  const node = {
    tagName: tag.toUpperCase(),
    isFragment: tag === "fragment",
    parentElement: null,
    value: "",
    textContent: "",
    title: "",
    disabled: false,
    hidden: false,
    scrollTop: 0,
    scrollHeight: 100,
    clientHeight: 100,
    offsetWidth: 400,
    replaceChildrenCalls: 0,
    scrollToCalls: [],
    toggleAttribute() {},
    style: { setProperty() {}, removeProperty() {}, height: "", width: "", overflowY: "" },
    dataset: {},
    children: [],
    get innerHTML() { return _innerHTML; },
    set innerHTML(v) {
      _innerHTML = String(v);
      node.children = [];
    },
    get className() { return [...classes].join(" "); },
    set className(v) {
      classes.clear();
      for (const c of String(v || "").split(/\s+/).filter(Boolean)) classes.add(c);
    },
    classList: {
      add(...xs) { xs.forEach((x) => classes.add(x)); },
      remove(...xs) { xs.forEach((x) => classes.delete(x)); },
      toggle(x, force) {
        if (force === undefined) {
          if (classes.has(x)) { classes.delete(x); return false; }
          classes.add(x); return true;
        }
        if (force) classes.add(x); else classes.delete(x);
        return Boolean(force);
      },
      contains(x) { return classes.has(x); },
    },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.get(k) ?? null; },
    removeAttribute(k) { attrs.delete(k); },
    appendChild(child) {
      if (child && child.isFragment) {
        const items = child.children.splice(0);
        for (const item of items) node.appendChild(item);
        return child;
      }
      if (child.parentElement) {
        const i = child.parentElement.children.indexOf(child);
        if (i >= 0) child.parentElement.children.splice(i, 1);
      }
      child.parentElement = node;
      node.children.push(child);
      return child;
    },
    insertBefore(child, ref) {
      if (child && child.isFragment) {
        const items = child.children.splice(0);
        for (const item of items) node.insertBefore(item, ref);
        return child;
      }
      if (child.parentElement) {
        const i = child.parentElement.children.indexOf(child);
        if (i >= 0) child.parentElement.children.splice(i, 1);
      }
      const refIdx = ref ? node.children.indexOf(ref) : -1;
      child.parentElement = node;
      if (refIdx >= 0) node.children.splice(refIdx, 0, child);
      else node.children.push(child);
      return child;
    },
    append(...xs) { xs.forEach((x) => node.appendChild(x)); },
    remove() {
      if (!node.parentElement) return;
      const i = node.parentElement.children.indexOf(node);
      if (i >= 0) node.parentElement.children.splice(i, 1);
      node.parentElement = null;
    },
    replaceWith(next) {
      if (!node.parentElement) return;
      const parent = node.parentElement;
      const i = parent.children.indexOf(node);
      if (i >= 0) {
        next.parentElement = parent;
        parent.children.splice(i, 1, next);
        node.parentElement = null;
      }
    },
    replaceChildren(...xs) {
      node.replaceChildrenCalls++;
      for (const old of node.children) old.parentElement = null;
      node.children = [];
      for (const x of xs) node.appendChild(x);
    },
    querySelector(sel) {
      const m = sel.match(/^\[data-msg-id="([^"]+)"\]$/);
      if (m) return node.children.find((c) => c.dataset?.msgId === m[1]) || null;
      if (sel.startsWith(".runtime-picker-") || sel === ".unread-divider") {
        if (sel === ".unread-divider") return node.children.find((c) => c.classList.contains("unread-divider")) || null;
        return makeNode("span");
      }
      return null;
    },
    querySelectorAll() { return []; },
    contains(target) {
      let cur = target;
      while (cur) {
        if (cur === node) return true;
        cur = cur.parentElement;
      }
      return false;
    },
    closest: () => null,
    focus() {},
    scrollTo(opts) { node.scrollToCalls.push(opts); },
    addEventListener() {},
    getBoundingClientRect: () => ({ top: 0, bottom: 100, left: 0, right: 400, width: 400, height: 100 }),
  };
  return node;
}

const byId = new Map();
sandbox.document.getElementById = (id) => {
  if (!byId.has(id)) byId.set(id, makeNode());
  return byId.get(id);
};
sandbox.document.createElement = (tag) => makeNode(tag);
sandbox.document.createDocumentFragment = () => makeNode("fragment");
sandbox.document.hidden = false;
sandbox.document.visibilityState = "visible";
sandbox.window.matchMedia = () => ({ matches: false });

const storage = new Map();
sandbox.localStorage = {
  get length() { return storage.size; },
  key(i) { return [...storage.keys()][i] ?? null; },
  getItem(k) { return storage.has(k) ? storage.get(k) : null; },
  setItem(k, v) { storage.set(k, String(v)); },
  removeItem(k) { storage.delete(k); },
};

const mkMsg = (i) => ({
  id: `m_${String(i).padStart(3, "0")}`,
  thread_id: "thr_hist",
  role: i % 2 === 0 ? "user" : "assistant",
  content: `History message ${i}`,
  status: "done",
  created_at: `2026-11-29T10:${String(Math.floor(i / 60)).padStart(2, "0")}:${String(i % 60).padStart(2, "0")}Z`,
});

""" + checks)

    def test_split_anchor_survives_late_post_snapshot_and_pending_updates(self) -> None:
        self.run_history_node(r"""
const { readPaneThread, choicesByThread, approvalsByThread } = win.helpers;
conversationPanes.coordinator = {name: "coordinator", scrollByThread: new Map(), root: makeNode(), el: sandbox.document.getElementById};
sandbox.document.documentElement = makeNode("html");
sandbox.WebSocket = class { static OPEN = 1; };
sandbox.setInterval = sandbox.setTimeout = () => 0;
sandbox.CSS = {escape: id => id};
const tid = "thr_hist";
const pane = {activeThreadId: tid, selectSeq: 1};
const thread = {id: tid, role: "coordinator", status: "running", is_running: true};
const live = {...mkMsg(1), id: "live", status: "streaming"};
const before = {...mkMsg(1), id: "before"};
const reply = {...live, created_at: mkMsg(3).created_at};
const card = (id, source = live.id) => ({id, thread_id: tid, source_message_id: source});
const choice = source => ({...card("choice", source), status: "pending", choice: {}});
const approval = source => card("approval", source);
const pending = () => ({...approval(), status: "pending", approval: approval()});
const snapshot = source => ({thread: {...thread, pending_request: pending()},
  choices: [choice(source)], approvals: [approval(source)], messages: source === before.id ? [before, reply] : [live]});
connectWs();
const emit = (type, data) => state.ws.onmessage({data: JSON.stringify({type, data: {thread_id: tid, ...data}})});
const split = () => emit("message.split", {message: reply, before, request_ids: ["choice", "approval"]});
function load(source) {
  sandbox.fetch = async () => ({ok: true, json: async () => snapshot(source)});
  return readPaneThread(pane, tid, 1, state.threads[0]);
}
function checkCards() {
  assert.equal(choicesByThread.get(tid).get("choice").source_message_id, before.id);
  assert.equal(approvalsByThread.get(tid).get("approval").source_message_id, before.id);
}
function checkPending() {
  const request = state.threads[0].pending_request;
  assert.equal(request.source_message_id, before.id);
  assert.equal(request.approval.source_message_id, before.id);
}
(async () => {
  // GET already sees the split. A later POST still names the live row.
  state.threads = [thread];
  await load(before.id);
  split();
  applyChoiceUpdate({...choice(), status: "completed"});
  rememberApproval({...approval(), decision: "denied"});
  checkCards();
  forgetThread(tid);
  rememberChoice(choice());
  assert.equal(choicesByThread.get(tid).get("choice").source_message_id, live.id);
  forgetThread(tid);

  // The split arrives while the first GET is still in flight.
  state.threads = [thread];
  const loading = load(live.id);
  split();
  await loading;
  checkCards();
  checkPending();
  emit("thread.updated", {thread: {...thread, title: "updated", pending_request: pending()}});
  assert.equal(state.threads[0].title, "updated");
  checkPending();
  rememberChoice(choice("unrelated"));
  assert.equal(choicesByThread.get(tid).get("choice").source_message_id, "unrelated");
})().catch(err => {console.error(err); process.exitCode = 1;});
""")

    def test_ws_steer_keeps_choice_and_approval_cards_before_reply(self) -> None:
        self.run_history_node(r"""
const tid = "thr_hist";
sandbox.document.documentElement = makeNode("html");
sandbox.WebSocket = class { static OPEN = 1; };
sandbox.setInterval = sandbox.setTimeout = () => 0;
sandbox.CSS = {escape: id => id};
sandbox.fetch = async () => ({ok: true, json: async () => ({projects: []})});
const pane = conversationPanes.coordinator = {name: "coordinator", root: makeNode(), activeThreadId: tid,
  el: sandbox.document.getElementById, readVisit: {}, stickToBottom: true};
const list = pane.el("message-list");
const rows = () => list.children.filter(el => el.classList.contains("msg-wrap"));
const child = (row, cls) => row.children.find(el => el.classList.contains(cls));
const live = {...mkMsg(1), id: "live", status: "streaming", author_label: "agy:", content: ""};
const before = {...live, id: "before", status: "done"};
const answer = {...mkMsg(2), content: "Table", choice_request_id: "format"};
const reply = {...live, created_at: mkMsg(3).created_at};
const choice = {id: "format", thread_id: tid, source_message_id: live.id, status: "completed",
  question: "Format?", resolution_summary: answer.content, choice: {answer: {other_text: answer.content}}};
const approval = {id: "check", thread_id: tid, source_message_id: live.id, decision: "denied",
  action: "Check", target: "fixture"};
const split = {message: reply, before, after_id: answer.id, request_ids: [choice.id, approval.id]};
state.threads = [{id: tid, role: "coordinator", status: "running"}];
state.loadedThreads.add(tid);
state.messagesByThread[tid] = [live];
connectWs();
const emit = (type, data) => state.ws.onmessage({data: JSON.stringify({type, data: {thread_id: tid, ...data}})});
rememberChoice({...choice});
rememberApproval({...approval});
emit("message.created", {message: answer});
assert.deepEqual(rows().map(row => row.dataset.msgId), ["live"]);
emit("message.split", split);
function checkCards() {
  assert.deepEqual(rows().map(row => row.dataset.msgId), ["before", "live"]);
  const [anchor, tail] = rows();
  assert.equal(child(anchor, "choice-card").dataset.msgId, answer.id);
  assert.equal(child(anchor, "approval-card").dataset.approvalId, approval.id);
  assert.ok(!child(anchor, "msg-bubble") && !child(anchor, "work-live-status"));
  assert.ok(child(anchor, "msg-meta").classList.contains("is-quiet"));
  assert.match(child(anchor, "msg-meta").innerHTML, />agy<\/span>/);
  assert.equal(child(child(anchor, "msg-hover-footer").children[0], "msg-hover-author").textContent, "agy");
  assert.ok(!child(tail, "choice-card") && !child(tail, "approval-card"));
}
checkCards();
// A late response, a replayed create and patches to either row must not
// detach the card or turn its answer jump target into a second bubble.
applyChoiceUpdate(choice);
rememberApproval(approval);
emit("message.created", {message: answer});
emit("message.updated", {message: answer});
emit("message.updated", {message: {...reply, content: "Working"}});
emit("message.done", {message: {...reply, status: "done", content: "Table ready."}});
checkCards();
assert.match(child(rows()[1], "msg-bubble").innerHTML, /Table ready/);
applyChoiceUpdate({...choice, id: "later"});
emit("message.split", split);
assert.equal(child(rows()[1], "choice-card").dataset.choiceId, "later");
assert.equal(child(rows()[0], "choice-card").dataset.choiceId, "format");
""")

    def test_assistant_author_labels_in_workspace_and_chat(self) -> None:
        self.run_history_node(r"""
const { buildMessageHoverChrome, replyAuthorLabel, ensureLiveMessage } = sandbox.window.helpers;
const pane = { name: "coordinator", activeThreadId: "thr_hist" };
for (const mode of ["projects", "chat"]) {
  state.appMode = mode;
  for (const [label, expected] of [["agy:", "agy"], ["agy", "agy"], ["agy::", "agy"],
      ["agy:gemini-4-neon-high", "agy:gemini-4-neon-high"]]) {
    const message = {...mkMsg(1), author_label: label};
    const footer = buildMessageHoverChrome(pane, message, {hasBlocks: true});
    const author = footer.children[0].children.find(el => el.className === "msg-hover-author");
    assert.equal(author.textContent, expected);
    assert.equal(replyAuthorLabel(pane, message), expected);
  }
}
assert.equal(replyAuthorLabel(pane, {...mkMsg(2), author_label: "Name:"}), "Name:");
for (const model of ["", "  ", undefined, "gemini-4-neon-high"]) {
  state.threads = [{id: "thr_hist", driver: "agy", model}];
  state.messagesByThread.thr_hist = [];
  assert.equal(ensureLiveMessage("thr_hist", "live").author_label, model?.trim() ? "agy:" + model : "agy");
}
""")

    def test_queued_choice_preview_refreshes_on_choice_and_history_arrival(self) -> None:
        self.run_history_node(r"""
async function run() {
  const source = mkMsg(1), tid = source.thread_id;
  const pane = conversationPanes.coordinator = {name: "coordinator", root: makeNode(), activeThreadId: tid,
    el: sandbox.document.getElementById, readVisit: {}, cachedMessages: [source], stickToBottom: true};
  sandbox.document.documentElement = makeNode("html");
  state.threads = [{id: tid, role: "coordinator", status: "running"}];
  state.loadedThreads.add(tid);
  state.messagesByThread[tid] = [mkMsg(2)];
  const tray = pane.el("composer-queue");
  const answer = {id: "queued", choice_request_id: "format", content: "Table"};
  updateComposerQueue(tid, [{id: "queued", content: "Table"}]);
  assert.match(tray.innerHTML, /data-queue-edit/);
  for (const row of [answer, {...answer, is_request_reply: true}]) {
    updateComposerQueue(tid, [row]);
    assert.doesNotMatch(tray.innerHTML, /queue-actions|data-queue-(edit|delete|steer)/);
  }
  assert.match(tray.innerHTML, /Table/);
  applyChoiceUpdate({id: "format", thread_id: tid, source_message_id: source.id, status: "completed",
    question: "Format?", resolution_summary: "Table", choice: {answer: {other_text: "Table"}}});
  assert.match(tray.innerHTML, /Format\?/);
  pane.cachedMessages = null;
  renderComposerQueue(pane);
  assert.match(tray.innerHTML, /Table/);
  getThreadHistoryState(tid).hasMore = true;
  sandbox.fetch = async () => ({ok: true, json: async () => ({messages: [source], has_more: false})});
  assert.ok(await loadOlderMessages(pane));
  assert.match(tray.innerHTML, /Format\?/);
  assert.doesNotMatch(tray.innerHTML, /Table/);
  state.messagesByThread[tid][0].remote_peer = {};
  renderComposerQueue(pane);
  assert.match(tray.innerHTML, /Table/);
}
run().catch(err => { console.error(err); process.exit(1); });
""")

    def test_active_snapshot_survives_waiting_user_update_during_fetch(self) -> None:
        self.run_history_node(r"""
async function run() {
  const tid = "thr_hist";
  const thread = {id: tid, project_id: "proj_1", role: "coordinator", status: "waiting_user",
    updated_at: mkMsg(2).created_at};
  const live = {...mkMsg(1), status: "streaming", content: "Please confirm", tool_calls: []};
  state.messagesByThread[tid] = [mkMsg(0)];
  sandbox.document.documentElement = makeNode("html");
  const pane = conversationPanes.coordinator = {name: "coordinator", root: makeNode(),
    el: sandbox.document.getElementById, scrollByThread: new Map(), readVisit: {}, selectSeq: 0};
  state.threads = [thread];
  sandbox.WebSocket = class { static OPEN = 1; };
  sandbox.setInterval = sandbox.setTimeout = () => 0;
  connectWs();
  sandbox.fetch = async url => {
    if (!String(url).endsWith("/api/threads/" + tid)) return {ok: true, json: async () => ({projects: []})};
    // No live row is cached yet. A usage event changes the summary while
    // the first GET, which knows the turn is still running, is in flight.
    state.ws.onmessage({data: JSON.stringify({type: "thread.updated",
      data: {thread: {...thread, updated_at: mkMsg(3).created_at, context_tokens: 123}}})});
    return {ok: true, json: async () => ({thread: {...thread, is_running: true}, messages: [mkMsg(0), live]})};
  };
  await hydratePane(pane, tid, {deferSidebar: true});
  assert.equal(state.threads[0].context_tokens, 123);
  assert.equal(state.threads[0].is_running, true);
  assert.equal(state.messagesByThread[tid].at(-1).content, live.content);
  assert.equal(state.messagesByThread[tid].at(-1).status, "streaming");
  clearWsTimers();
}
run().catch(err => { console.error(err); process.exit(1); });
""")

    def test_refresh_updates_history_when_first_incoming_stream_is_trimmed(self) -> None:
        self.run_history_node(r"""
async function run() {
  const tid = "thr_hist";
  const thread = {id: tid, project_id: "proj_1", role: "coordinator", status: "idle"};
  sandbox.document.documentElement = makeNode("html");
  const pane = conversationPanes.coordinator = {name: "coordinator", root: makeNode(),
    el: sandbox.document.getElementById, scrollByThread: new Map(), readVisit: {}, selectSeq: 0};
  state.threads = [thread];
  state.loadedThreads.add(tid);
  state.messagesByThread[tid] = [mkMsg(2), mkMsg(3)];
  const history = getThreadHistoryState(tid);
  const page = [{...mkMsg(1), status: "streaming"}, mkMsg(2), mkMsg(3)];
  sandbox.fetch = async () => ({ok: true, json: async () => ({
    thread, messages: page, has_more: true, previous_message_id: mkMsg(0).id,
  })});
  await hydratePane(pane, tid, {deferSidebar: true});
  assert.deepEqual(Array.from(state.messagesByThread[tid], m => m.id), [mkMsg(2).id, mkMsg(3).id]);
  assert.equal(history.hasMore, true);
  assert.equal(history.previousMessageId, mkMsg(0).id);
  assert.equal(pane.readVisit.previousMessageId, mkMsg(0).id);
}
run().catch(err => { console.error(err); process.exit(1); });
""")

    def test_reopening_unmounted_thread_recovers_missing_settlement(self) -> None:
        self.run_history_node(r"""
async function run() {
  const tid = "thr_hist";
  const thread = {id: tid, project_id: "proj_1", role: "coordinator", status: "idle"};
  sandbox.document.documentElement = makeNode("html");
  const pane = conversationPanes.coordinator = {name: "coordinator", root: makeNode(),
    el: sandbox.document.getElementById, scrollByThread: new Map(), readVisit: {}, selectSeq: 0};
  sandbox.WebSocket = class { static OPEN = 1; };
  sandbox.setInterval = sandbox.setTimeout = () => 0;
  connectWs();
  const emit = (type, data) => state.ws.onmessage({data: JSON.stringify({type, data})});
  state.loadedThreads.add("thr_complete");
  state.messagesByThread.thr_complete = [mkMsg(0)];
  for (const reconnect of [false, true]) {
    pane.activeThreadId = null;
    state.threads = [{...thread, status: "running"}];
    state.loadedThreads.add(tid);
    state.messagesByThread[tid] = [mkMsg(0), {...mkMsg(1), status: "streaming"}];
    // The cached history was complete, or an older page was still loading.
    state.historyByThread[tid] = {hasMore: reconnect, loading: reconnect, seq: 1};
    sandbox.fetch = async () => ({ok: true, json: async () => ({projects: []})});
    if (reconnect) {
      const refresh = win.helpers.refreshWsSnapshot();
      state.projectLoadSeq++; // Navigation wins the race with /api/projects.
      await refresh;
    } else {
      emit("thread.updated", {thread});
    }
    assert.equal(state.loadedThreads.has(tid), false);
    assert.ok(state.loadedThreads.has("thr_complete"));

    // The new arrival overlaps the latest page but cannot anchor the old prefix.
    emit("message.created", {thread_id: tid, message: mkMsg(2)});
    const ids = () => Array.from(state.messagesByThread[tid], m => m.id);
    assert.deepEqual(ids(), ["m_000", "m_002"]);
    sandbox.fetch = async () => ({ok: true, json: async () => ({
      thread, messages: [mkMsg(2)], previous_message_id: "m_001", has_more: true,
    })});
    await hydratePane(pane, tid, {deferSidebar: true});
    assert.deepEqual(ids(), ["m_002"]);
    assert.equal(state.historyByThread[tid].hasMore, true);
    assert.equal(pane.readVisit.previousMessageId, "m_001");
    sandbox.fetch = async () => ({ok: true, json: async () => ({messages: [mkMsg(0), mkMsg(1)], has_more: false})});
    assert.ok(await loadOlderMessages(pane));
    assert.deepEqual(ids(), ["m_000", "m_001", "m_002"]);
  }
}
run().catch(err => { console.error(err); process.exit(1); });
""")

    def test_scroll_top_older_messages_pagination_anchor_and_refresh_preservation(self) -> None:
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        css = frontend_source("css")
        i18n_src = (APP_ROOT / "static" / "i18n.js").read_text(encoding="utf-8")
        self.assertIn('id="messages-history-loader"', html)
        self.assertIn('id="btn-load-earlier"', html)
        self.assertLess(html.index('id="messages-history-loader"'), html.index('id="message-list"'))
        for selector in (".messages-history-loader {", ".btn-load-earlier {", ".btn-load-earlier.is-loading {", ".history-spinner {"):
            self.assertIn(selector, css)
        for key in ("history.loadEarlier", "history.loadingEarlier", "history.loadFailed"):
            self.assertGreaterEqual(i18n_src.count(f'"{key}"'), 2, f"Missing EN/ZH i18n key {key}")

        self.run_history_node(r"""
// 1. mergeThreadMessages with preserveOlderPrefix keeps older pages across contiguous refreshes,
//    and resets cleanly on disjoint gaps so no silent hole appears in the middle.
const loadedAll = Array.from({ length: 100 }, (_, i) => mkMsg(i));
const refreshOverlap = Array.from({ length: 40 }, (_, i) => mkMsg(61 + i)); // m_061..m_100
const mergedContiguous = mergeThreadMessages(loadedAll, refreshOverlap, undefined, {
  previousMessageId: "m_060",
  preserveOlderPrefix: true,
});
assert.equal(mergedContiguous.length, 101);
assert.equal(mergedContiguous[0].id, "m_000");
assert.equal(mergedContiguous[100].id, "m_100");

// Exact boundary (zero overlap in incoming, previousMessageId matches last cached item).
const boundaryPrev = Array.from({ length: 20 }, (_, i) => mkMsg(i)); // m_000..m_019
const boundaryNext = Array.from({ length: 40 }, (_, i) => mkMsg(20 + i)); // m_020..m_059
const mergedBoundary = mergeThreadMessages(boundaryPrev, boundaryNext, undefined, {
  previousMessageId: "m_019",
  preserveOlderPrefix: true,
});
assert.equal(mergedBoundary.length, 60);
assert.equal(mergedBoundary[0].id, "m_000");
assert.equal(mergedBoundary[59].id, "m_059");

// Disjoint gap (m_020..m_049 missing between cached m_000..m_019 and incoming m_050..m_089): must NOT create a hole.
const disjointIncoming = Array.from({ length: 40 }, (_, i) => mkMsg(50 + i));
const mergedDisjoint = mergeThreadMessages(boundaryPrev, disjointIncoming, undefined, {
  previousMessageId: "m_049",
  preserveOlderPrefix: true,
});
assert.equal(mergedDisjoint.length, 40);
assert.equal(mergedDisjoint[0].id, "m_050");

// 2. cacheThreadMessages records hasMore when truncated to 40 OR when historyByThread says hasMore.
state.historyByThread["thr_hist"] = { hasMore: false, previousMessageId: "", loading: false, error: false, seq: 0 };
cacheThreadMessages("thr_hist", loadedAll);
const cachedTruncated = readThreadCache("thr_hist");
assert.equal(cachedTruncated.messages.length, 40);
assert.equal(cachedTruncated.hasMore, true, "caching a 100-message thread down to 40 must set hasMore=true");

cacheThreadMessages("thr_short", Array.from({ length: 5 }, (_, i) => mkMsg(i)));
assert.equal(readThreadCache("thr_short").hasMore, false);

// 3. End-to-end loadOlderMessages: scroll-to-top trigger, in-flight dedup, incremental head-prepend,
//    height-delta scroll anchor preservation, error retry, and hydratePane preservation.
const paneEls = new Map();
const paneEl = (id) => {
  if (!paneEls.has(id)) paneEls.set(id, makeNode());
  return paneEls.get(id);
};
const box = paneEl("messages-container");
const list = paneEl("message-list");
const loader = paneEl("messages-history-loader");
const loadBtn = paneEl("btn-load-earlier");
loader.classList.add("hidden");
paneEl("btn-scroll-bottom").classList.add("hidden");
paneEl("worker-plan").classList.add("hidden");
Object.defineProperty(box, "scrollHeight", {
  configurable: true,
  get() {
    const loaderH = loader.classList.contains("hidden") ? 0 : 40;
    return Math.max(100, loaderH + list.children.length * 120);
  },
});
box.clientHeight = 360;

const thread = {
  id: "thr_hist",
  project_id: "proj_1",
  role: "coordinator",
  status: "idle",
  driver: "claude",
  model: "sonnet",
  last_read_message_id: "m_099",
  read_watermark_set: true,
  created_at: "2026-11-29T10:00:00Z",
};
state.activeProjectId = "proj_1";
state.activeProject = { id: "proj_1", name: "Alpha" };
state.projects = [state.activeProject];
state.threads = [thread];
state.loadedThreads.add(thread.id);
state.messagesByThread[thread.id] = Array.from({ length: 40 }, (_, i) => mkMsg(40 + i)); // m_040..m_079
state.historyByThread[thread.id] = { hasMore: true, previousMessageId: "m_039", loading: false, error: false, seq: 0 };

const pane = {
  name: "coordinator",
  root: makeNode("section"),
  activeThreadId: thread.id,
  elements: paneEls,
  el: paneEl,
  stickToBottom: true,
  lastMessageScrollTop: 0,
  messageScrollInputUntil: 0,
  messageJumpTarget: null,
  messageJumpKind: "bottom",
  messageJumpTimer: null,
  selectSeq: 0,
  cachedMessages: null,
  cachedHasMore: false,
  pendingOlderAutoLoad: false,
  readVisit: { ready: true, previousMessageId: "m_039" },
  pendingMessageSend: null,
  lastRenderedSignature: "",
  scrollByThread: new Map(),
};
pane.root.hidden = false;
conversationPanes.coordinator = pane;
conversationPanes.worker = {
  name: "worker",
  root: makeNode("section"),
  activeThreadId: null,
  elements: new Map(),
  el: () => makeNode(),
  stickToBottom: true,
  lastMessageScrollTop: 0,
  messageScrollInputUntil: 0,
  messageJumpTarget: null,
  messageJumpKind: "bottom",
  messageJumpTimer: null,
  selectSeq: 0,
  cachedMessages: null,
  cachedHasMore: false,
  pendingOlderAutoLoad: false,
  readVisit: { ready: false },
  pendingMessageSend: null,
  lastRenderedSignature: "",
  scrollByThread: new Map(),
};
conversationPanes.worker.root.hidden = true;

async function run() {
  let fetchCalls = [];
  let deferred = null;
  let nextMode = "ok";
  sandbox.fetch = (url) => {
    fetchCalls.push(String(url));
    return new Promise((resolve, reject) => {
      deferred = { resolve, reject, url: String(url), mode: nextMode };
    });
  };

  // Initial render: 40 messages, loader visible in idle state.
  renderMessages(pane);
  assert.equal(list.children.length, 40);
  assert.equal(loader.classList.contains("hidden"), false, "loader must be visible when hasMore=true");
  assert.equal(loadBtn.disabled, false);
  assert.equal(loadBtn.innerHTML.includes("Load earlier messages"), true);
  const el40 = list.children[0];
  const el41 = list.children[1];
  const el79 = list.children[39];
  const replaceCallsBeforePrepend = list.replaceChildrenCalls;

  // Scroll to top (scrollTop = 40 <= OLDER_LOAD_THRESHOLD_PX) -> auto-triggers single fetch.
  box.scrollTop = 40;
  handleMessageScroll(pane, box, true);
  assert.equal(pane.stickToBottom, false, "scrolling up to top must disengage stickToBottom");
  assert.equal(fetchCalls.length, 1);
  assert.equal(fetchCalls[0], "/api/threads/thr_hist/messages?before=m_040&limit=40");
  assert.equal(loadBtn.disabled, true);
  assert.equal(loadBtn.getAttribute("aria-busy"), "true");
  assert.equal(loadBtn.classList.contains("is-loading"), true);
  assert.equal(loadBtn.innerHTML.includes("Loading earlier messages"), true);

  // Duplicate scroll events while in-flight MUST NOT trigger another fetch.
  box.scrollTop = 10;
  handleMessageScroll(pane, box, true);
  box.scrollTop = 0;
  handleMessageScroll(pane, box, true);
  assert.equal(fetchCalls.length, 1, "in-flight guard must suppress duplicate fetches");

  // Simulate transient network failure first -> enters retryable error state and suppresses scroll spam.
  deferred.reject(new Error("network down"));
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(state.historyByThread[thread.id].loading, false);
  assert.equal(state.historyByThread[thread.id].error, true);
  assert.equal(loadBtn.disabled, false);
  assert.equal(loadBtn.classList.contains("is-error"), true);
  assert.equal(loadBtn.innerHTML.includes("Retry"), true);
  box.scrollTop = 5;
  handleMessageScroll(pane, box, true);
  assert.equal(fetchCalls.length, 1, "error state must not auto-retry spam on scroll");

  // Manual click retries cleanly and prepends final page m_000..m_039 with has_more=false.
  // A live row observed before m_040 has no server position yet. The page
  // supplies it, while a newer progress update arrives during the request.
  const pending = {...mkMsg(39), created_at: "", status: "streaming", content: "Draft"};
  state.messagesByThread[thread.id].unshift(pending);
  const preHeight = box.scrollHeight;
  const retryPromise = loadOlderMessages(pane, { fromScroll: false });
  assert.equal(fetchCalls.length, 2);
  assert.equal(fetchCalls[1], "/api/threads/thr_hist/messages?before=m_040&limit=40");
  pending.work_trace = [{kind: "commentary", text: "Checking"}];
  deferred.resolve({
    ok: true,
    status: 200,
    json: async () => ({
      thread_id: thread.id,
      messages: Array.from({ length: 40 }, (_, i) => mkMsg(i)),
      previous_message_id: "",
      has_more: false,
    }),
  });
  await retryPromise;

  assert.equal(state.messagesByThread[thread.id].length, 80);
  assert.equal(state.messagesByThread[thread.id][39].created_at, mkMsg(39).created_at);
  assert.equal(state.messagesByThread[thread.id][39].content, mkMsg(39).content);
  assert.equal(state.messagesByThread[thread.id][39].work_trace[0].text, "Checking");
  assert.equal(state.messagesByThread[thread.id][0].id, "m_000");
  assert.equal(list.children.length, 80);
  assert.equal(list.replaceChildrenCalls, replaceCallsBeforePrepend, "head-prepend must NOT call replaceChildren");
  assert.strictEqual(list.children[40], el40, "m_040 DOM node identity must be preserved on prepend");
  assert.strictEqual(list.children[41], el41, "m_041 DOM node identity must be preserved on prepend");
  assert.strictEqual(list.children[79], el79, "m_079 DOM node identity must be preserved on prepend");
  assert.equal(loader.classList.contains("hidden"), true, "loader must hide once oldest message is loaded");
  assert.equal(pane.readVisit.previousMessageId, "", "readVisit.previousMessageId must clear at start of thread");
  const expectedScrollTop = 5 + (box.scrollHeight - preHeight);
  assert.equal(box.scrollTop, expectedScrollTop, `scrollTop must preserve height delta (got ${box.scrollTop}, want ${expectedScrollTop})`);

  // Subsequent hydratePane refresh returning only latest 40 (m_041..m_080) MUST NOT wipe m_000..m_040!
  sandbox.fetch = async (url) => ({
    ok: true,
    status: 200,
    json: async () => ({
      thread,
      messages: Array.from({ length: 40 }, (_, i) => mkMsg(41 + i)),
      previous_message_id: "m_040",
      has_more: true,
      queue: [],
      approvals: [],
    }),
  });
  await hydratePane(pane, thread.id);
  assert.equal(state.messagesByThread[thread.id].length, 81, "hydratePane refresh must keep loaded older messages");
  assert.equal(state.messagesByThread[thread.id][0].id, "m_000");
  assert.equal(state.messagesByThread[thread.id][80].id, "m_080");
  assert.equal(state.historyByThread[thread.id].hasMore, false, "hasMore must stay false when older prefix is preserved");
  assert.equal(loader.classList.contains("hidden"), true, "loader must stay hidden after refresh");
  assert.equal(list.replaceChildrenCalls, replaceCallsBeforePrepend, "refresh appending m_080 must stay incremental");
  assert.strictEqual(list.children[40], el40, "existing DOM nodes must stay untouched across refresh");

  // A missed settlement in the prefix invalidates the old end-of-history flag.
  state.messagesByThread[thread.id][39].status = "streaming";
  await hydratePane(pane, thread.id);
  assert.equal(state.messagesByThread[thread.id][0].id, "m_041");
  assert.equal(state.historyByThread[thread.id].hasMore, true);
  assert.equal(pane.readVisit.previousMessageId, "m_040");
  assert.equal(loader.classList.contains("hidden"), false);
  sandbox.fetch = async (url) => {
    fetchCalls.push(String(url));
    return {ok: true, json: async () => ({
      messages: loadedAll.slice(1, 41), previous_message_id: "m_000", has_more: true,
    })};
  };
  assert.equal(await loadOlderMessages(pane), true);
  assert.equal(fetchCalls.at(-1), "/api/threads/thr_hist/messages?before=m_041&limit=40");
  assert.deepEqual(Array.from(state.messagesByThread[thread.id], m => m.id), loadedAll.slice(1, 81).map(m => m.id));
  assert.equal(state.messagesByThread[thread.id][38].status, "done");
  console.log("SCROLL_TOP_PAGINATION_OK");
}

run().catch((err) => { console.error(err); process.exit(1); });
""")

    def test_project_reviews_polling_skips_projects_without_active_worktree_workers(self) -> None:
        self.run_frontend_node(r"""
async function run() {
  const reviewFetches = [];
  const scheduledTimeouts = [];
  let intervalFn = null;
  let intervalMs = 0;

  sandbox.document.hidden = false;
  sandbox.document.getElementById = (id) => {
    if (id === "modal-project") return { classList: { contains: (c) => c === "hidden" } };
    if (id === "user-label") return { textContent: "" };
    return null;
  };
  sandbox.setInterval = (fn, ms) => {
    intervalFn = fn;
    intervalMs = ms;
    return 1;
  };
  sandbox.setTimeout = (fn, ms) => {
    const entry = { fn, ms, cleared: false };
    scheduledTimeouts.push(entry);
    return entry;
  };
  sandbox.clearTimeout = (entry) => {
    if (entry && typeof entry === "object") entry.cleared = true;
  };
  sandbox.fetch = async (url) => {
    if (String(url).endsWith("/api/meta")) {
      return {
        ok: true,
        status: 200,
        json: async () => ({
          user: "dev-local",
          catalog: { drivers: [], defaults: {} },
          efforts: {},
          approval_decisions: true,
        }),
      };
    }
    if (String(url).includes("/reviews")) {
      reviewFetches.push(String(url));
      return { ok: true, status: 200, json: async () => ({ reviews: [] }) };
    }
    throw new Error(`unexpected fetch: ${url}`);
  };

  // Start the 12s review polling interval via loadMeta without an active project.
  state.activeProjectId = null;
  state.threads = [];
  const metaRes = await loadMeta({ showToast: false, suppressUserReset: true });
  assert.equal(metaRes.ok, true);
  assert.equal(typeof intervalFn, "function");
  assert.equal(intervalMs, 12000);
  assert.equal(reviewFetches.length, 0);

  // 1. Non-Git / zero-worktree project (only Coordinator) skips /reviews polling.
  state.activeProjectId = "proj_nogit";
  state.activeProjectIsGit = false;
  state.threads = [
    { id: "thr_coord", role: "coordinator", status: "idle", workspace_mode: "shared", branch_name: "", base_branch: "" },
  ];
  assert.equal(hasActiveBranchWorker("proj_nogit"), false);
  await refreshProjectReviews("proj_nogit");
  scheduleProjectReviews("proj_nogit");
  intervalFn();
  assert.equal(scheduledTimeouts.length, 0, "non-Git project must not schedule review timers");
  assert.equal(reviewFetches.length, 0, "non-Git project must not hit /reviews");

  // 2. Project with shared workers and resolved worktree workers still skips /reviews polling.
  state.activeProjectId = "proj_idle_wt";
  state.activeProjectIsGit = true;
  state.threads = [
    { id: "thr_coord2", role: "coordinator", status: "idle", workspace_mode: "shared", branch_name: "", base_branch: "" },
    { id: "thr_shared", role: "worker", status: "idle", workspace_mode: "shared", branch_name: "", base_branch: "" },
    { id: "thr_resolved", role: "worker", status: "resolved", workspace_mode: "worktree", branch_name: "wt/done", base_branch: "main" },
  ];
  assert.equal(hasActiveBranchWorker("proj_idle_wt"), false);
  await refreshProjectReviews("proj_idle_wt");
  scheduleProjectReviews("proj_idle_wt");
  intervalFn();
  assert.equal(scheduledTimeouts.length, 0, "resolved-only worktrees must not schedule review timers");
  assert.equal(reviewFetches.length, 0, "resolved-only worktrees must not hit /reviews");

  // 3. Project with an active (non-resolved) Git worktree worker polls normally.
  state.activeProjectId = "proj_active_wt";
  state.threads = [
    { id: "thr_coord3", role: "coordinator", status: "idle", workspace_mode: "shared", branch_name: "", base_branch: "" },
    { id: "thr_wt", role: "worker", status: "idle", workspace_mode: "worktree", branch_name: "wt/feat", base_branch: "main" },
  ];
  assert.equal(hasActiveBranchWorker("proj_active_wt"), true);
  await refreshProjectReviews("proj_active_wt");
  assert.deepEqual(reviewFetches, ["/api/projects/proj_active_wt/reviews"]);

  // Hidden tab skips 12s interval even with an active worktree worker.
  sandbox.document.hidden = true;
  intervalFn();
  assert.equal(scheduledTimeouts.length, 0, "hidden document must not poll");

  // Visible tab with active worktree worker triggers scheduled /reviews poll on 12s tick.
  sandbox.document.hidden = false;
  intervalFn();
  assert.equal(scheduledTimeouts.length, 1);
  assert.equal(scheduledTimeouts[0].cleared, false);
  scheduledTimeouts[0].fn();
  await new Promise((r) => setImmediate(r));
  assert.deepEqual(reviewFetches, [
    "/api/projects/proj_active_wt/reviews",
    "/api/projects/proj_active_wt/reviews",
  ]);
}

run().catch((err) => { console.error(err); process.exit(1); });
""")

    def test_ios_standalone_pwa_download_markup_css_and_i18n(self) -> None:
        html = (APP_ROOT / "static" / "index.html").read_text(encoding="utf-8")
        css = frontend_source("css")
        js = frontend_source("js")
        i18n_src = (APP_ROOT / "static" / "i18n.js").read_text(encoding="utf-8")

        for anchor_id in ("btn-export-md", "lib-modal-download", "img-modal-download", "fp-download"):
            self.assertRegex(html, rf'<a[^>]*id="{anchor_id}"[^>]*\bdownload\b')
        self.assertIn("wireStandalonePwaDownloads();", js)
        self.assertIn('document.addEventListener("click", (event) => handleStandalonePwaDownloadClick(event), true);', js)
        self.assertIn(".toast.toast-interactive {", css)
        self.assertIn("pointer-events: auto;", css.split(".toast.toast-interactive {", 1)[1].split("}", 1)[0])
        self.assertIn(".download-btn.is-downloading,", css)
        for needle in (
            '"download.readyToSave": "Ready to save {name}"',
            '"download.saveOrShare": "Save / Share"',
            '"download.failed": "Download failed: {msg}"',
            '"download.readyToSave": "已准备好保存 {name}"',
            '"download.saveOrShare": "保存 / 分享"',
            '"download.failed": "下载失败：{msg}"',
        ):
            self.assertIn(needle, i18n_src)

    def test_ios_standalone_pwa_safe_downloads_via_node(self) -> None:
        self.run_frontend_node(r"""
function makeEl(tag, attrs = {}) {
  const classes = new Set((attrs.className || "").split(/\s+/).filter(Boolean));
  const attrMap = new Map();
  for (const [k, v] of Object.entries(attrs.attrs || {})) attrMap.set(k, String(v));
  const listeners = new Map();
  const children = [];
  const el = {
    tagName: tag.toUpperCase(),
    id: attrs.id || "",
    href: attrs.href || "",
    download: attrs.download ?? "",
    type: "",
    textContent: "",
    innerHTML: "",
    title: "",
    disabled: false,
    style: {},
    dataset: {},
    children,
    parentNode: null,
    isConnected: true,
    classList: {
      add: (...names) => names.forEach((n) => classes.add(n)),
      remove: (...names) => names.forEach((n) => classes.delete(n)),
      toggle: (n, force) => (force === undefined ? (classes.has(n) ? classes.delete(n) : classes.add(n)) : (force ? classes.add(n) : classes.delete(n))),
      contains: (n) => classes.has(n),
    },
    set className(val) {
      classes.clear();
      String(val || "").split(/\s+/).filter(Boolean).forEach((n) => classes.add(n));
    },
    get className() { return [...classes].join(" "); },
    hasAttribute: (k) => attrMap.has(k) || (k === "download" && attrs.hasDownload === true) || (k === "href" && Boolean(el.href)),
    getAttribute: (k) => {
      if (attrMap.has(k)) return attrMap.get(k);
      if (k === "download" && attrs.hasDownload) return el.download;
      if (k === "href") return el.href || null;
      return null;
    },
    setAttribute: (k, v) => attrMap.set(k, String(v)),
    removeAttribute: (k) => attrMap.delete(k),
    appendChild: (child) => { child.parentNode = el; children.push(child); return child; },
    remove: () => {
      el.isConnected = false;
      if (el.parentNode) {
        const idx = el.parentNode.children.indexOf(el);
        if (idx >= 0) el.parentNode.children.splice(idx, 1);
        el.parentNode = null;
      }
    },
    addEventListener: (type, fn) => {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    click: () => {
      for (const fn of listeners.get("click") || []) fn({ target: el, preventDefault() {}, stopPropagation() {} });
    },
    closest: (sel) => (sel === "a" && tag.toLowerCase() === "a" ? el : null),
  };
  return el;
}

async function flushMicrotasks() {
  for (let i = 0; i < 8; i++) await new Promise((r) => setImmediate(r));
}

async function run() {
  const toastContainer = makeEl("div", { id: "toast-container" });
  const createdAnchors = [];
  const docListeners = [];

  sandbox.window.location = {
    href: "https://terrace.example/app/",
    origin: "https://terrace.example",
    pathname: "/app/",
    protocol: "https:",
    host: "terrace.example",
  };
  sandbox.location = sandbox.window.location;
  sandbox.document.getElementById = (id) => (id === "toast-container" ? toastContainer : null);
  sandbox.document.createElement = (tag) => {
    const el = makeEl(tag);
    if (tag === "a") createdAnchors.push(el);
    return el;
  };
  sandbox.document.body = makeEl("body");
  sandbox.document.addEventListener = (type, fn, capture) => {
    docListeners.push({ type, fn, capture: Boolean(capture) });
  };

  // 1. Platform & standalone PWA detection.
  assert.equal(isIOSStandalonePWA({
    navigator: { userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)", platform: "MacIntel", maxTouchPoints: 0 },
    matchMedia: () => ({ matches: false }),
  }), false, "desktop Chrome must not match iOS standalone PWA");

  assert.equal(isIOSStandalonePWA({
    navigator: { userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)", platform: "MacIntel", maxTouchPoints: 0 },
    matchMedia: () => ({ matches: true }),
  }), false, "macOS desktop standalone PWA must not match iOS standalone PWA");

  assert.equal(isIOSStandalonePWA({
    navigator: { userAgent: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_2 like Mac OS X)", platform: "iPhone", maxTouchPoints: 5, standalone: false },
    matchMedia: () => ({ matches: false }),
  }), false, "normal mobile Safari tab must not match standalone PWA");

  assert.equal(isIOSStandalonePWA({
    navigator: { userAgent: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_2 like Mac OS X)", platform: "iPhone", maxTouchPoints: 5, standalone: true },
    matchMedia: () => ({ matches: false }),
  }), true, "iPhone navigator.standalone=true must match");

  assert.equal(isIOSStandalonePWA({
    navigator: { userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)", platform: "MacIntel", maxTouchPoints: 5, standalone: false },
    matchMedia: (q) => ({ matches: q === "(display-mode: standalone)" }),
  }), true, "iPadOS standalone display-mode must match");

  // 2. Content-Disposition parsing & MIME inference.
  assert.equal(
    parseContentDispositionFilename("attachment; filename*=UTF-8''designer_spec_sheet.png"),
    "designer_spec_sheet.png",
  );
  assert.equal(
    parseContentDispositionFilename("attachment; filename*=UTF-8''%E8%AE%BE%E8%AE%A1%E7%A8%BF%20v2.png"),
    "设计稿 v2.png",
  );
  assert.equal(
    parseContentDispositionFilename('attachment; filename="thread-export.md"'),
    "thread-export.md",
  );
  assert.equal(
    inferDownloadMimeType("designer_spec_sheet.png", "application/octet-stream"),
    "image/png",
  );
  assert.equal(
    inferDownloadMimeType("workbench.md", "text/markdown; charset=utf-8"),
    "text/markdown",
  );
  assert.equal(
    inferDownloadMimeType("payload.bin", "application/octet-stream"),
    "application/octet-stream",
  );

  // 3. Desktop browser keeps direct <a download> completely untouched.
  sandbox.window.navigator = {
    userAgent: "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/131.0.0.0",
    platform: "Linux x86_64",
    maxTouchPoints: 0,
    standalone: false,
  };
  sandbox.window.matchMedia = () => ({ matches: false });
  const desktopLink = makeEl("a", {
    id: "img-modal-download",
    className: "icon-btn download-btn",
    href: "https://terrace.example/api/projects/p1/uploads/u1?download=1",
    download: "designer_spec_sheet.png",
    hasDownload: true,
  });
  let desktopPrevented = false;
  assert.equal(handleStandalonePwaDownloadClick({
    target: desktopLink,
    button: 0,
    defaultPrevented: false,
    preventDefault() { desktopPrevented = true; },
  }), false);
  assert.equal(desktopPrevented, false, "desktop click must preserve native <a download>");

  // 4. Wire capture-phase click listener and switch into simulated iOS Standalone PWA.
  wireStandalonePwaDownloads();
  assert.equal(docListeners.length, 1);
  assert.equal(docListeners[0].type, "click");
  assert.equal(docListeners[0].capture, true, "delegated download interceptor must use capture phase");

  const shareCalls = [];
  const openCalls = [];
  const fetchCalls = [];
  let canShareResult = true;
  let nextShareBehavior = null;

  sandbox.window.open = (...args) => { openCalls.push(args); return null; };
  sandbox.window.navigator = {
    userAgent: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_3 like Mac OS X) AppleWebKit/605.1.15 Mobile/15E148",
    platform: "iPhone",
    maxTouchPoints: 5,
    standalone: true,
    canShare: ({ files }) => Boolean(canShareResult && Array.isArray(files) && files.length === 1),
    share: async (payload) => {
      shareCalls.push(payload);
      if (typeof nextShareBehavior === "function") {
        const fn = nextShareBehavior;
        nextShareBehavior = null;
        return fn(payload);
      }
    },
  };

  const mockFiles = {
    "/api/projects/p1/uploads/img1?download=1": {
      body: new Uint8Array([0x89, 0x50, 0x4e, 0x47, 1, 2, 3, 4]),
      cd: "attachment; filename*=UTF-8''designer_spec_sheet.png",
      ct: "application/octet-stream",
    },
    "/api/projects/p1/uploads/doc1?download=1": {
      body: new TextEncoder().encode("attachment file bytes"),
      cd: "attachment; filename*=UTF-8''notes.txt",
      ct: "application/octet-stream",
    },
    "/api/projects/p1/files/raw?path=spec.pdf&download=1": {
      body: new TextEncoder().encode("%PDF-1.7"),
      cd: "attachment; filename*=UTF-8''spec.pdf",
      ct: "application/octet-stream",
    },
    "/api/projects/p1/library/lib1/download": {
      body: new Uint8Array([9, 8, 7, 6]),
      cd: "attachment; filename*=UTF-8''report.png",
      ct: "application/octet-stream",
    },
    "/api/threads/thr1/export": {
      body: new TextEncoder().encode("# Thread Transcript\n"),
      cd: "attachment; filename*=UTF-8''my-thread.md",
      ct: "text/markdown; charset=utf-8",
    },
  };

  sandbox.window.fetch = async (url, opts) => {
    fetchCalls.push({ url, opts });
    const parsed = new URL(url, "https://terrace.example");
    const key = parsed.pathname + parsed.search;
    const entry = mockFiles[key];
    if (!entry) return { ok: false, status: 404, headers: { get: () => "" }, blob: async () => new Blob([]) };
    return {
      ok: true,
      status: 200,
      headers: {
        get: (h) => {
          const lower = String(h).toLowerCase();
          if (lower === "content-disposition") return entry.cd;
          if (lower === "content-type") return entry.ct;
          return "";
        },
      },
      blob: async () => new Blob([entry.body], { type: entry.ct }),
    };
  };
  sandbox.fetch = sandbox.window.fetch;

  // Non-download links (Open in new tab, thread hash jump, external links) must NOT be intercepted.
  for (const nonDl of [
    makeEl("a", { id: "fp-open-new", href: "https://terrace.example/api/projects/p1/files/raw?path=spec.pdf" }),
    makeEl("a", { href: "#thread/thr1" }),
    makeEl("a", { href: "https://example.org/docs" }),
  ]) {
    let prevented = false;
    assert.equal(handleStandalonePwaDownloadClick({
      target: nonDl, button: 0, defaultPrevented: false, preventDefault() { prevented = true; },
    }), false);
    assert.equal(prevented, false);
  }

  // Intercept EVERY download entry point in iOS Standalone PWA.
  const entryPoints = [
    { id: "img-modal-download", className: "icon-btn download-btn", href: "https://terrace.example/api/projects/p1/uploads/img1?download=1", download: "designer_spec_sheet.png", expectedName: "designer_spec_sheet.png", expectedMime: "image/png" },
    { id: "fp-download", className: "icon-btn download-btn", href: "https://terrace.example/api/projects/p1/files/raw?path=spec.pdf&download=1", download: "spec.pdf", expectedName: "spec.pdf", expectedMime: "application/pdf" },
    { id: "lib-modal-download", className: "icon-btn download-btn", href: "https://terrace.example/api/projects/p1/library/lib1/download", download: "report.png", expectedName: "report.png", expectedMime: "image/png" },
    { id: "", className: "icon-btn download-btn", href: "https://terrace.example/api/projects/p1/uploads/doc1?download=1", download: "notes.txt", expectedName: "notes.txt", expectedMime: "text/plain" },
    { id: "btn-export-md", className: "btn btn-ghost btn-xs", href: "https://terrace.example/api/threads/thr1/export", download: "", expectedName: "my-thread.md", expectedMime: "text/markdown" },
  ];

  for (const ep of entryPoints) {
    const anchor = makeEl("a", { id: ep.id, className: ep.className, href: ep.href, download: ep.download, hasDownload: true });
    let prevented = false;
    const handled = docListeners[0].fn({
      target: anchor,
      button: 0,
      defaultPrevented: false,
      preventDefault() { prevented = true; },
    });
    assert.equal(handled, true, `entry point ${ep.id || ep.href} must be intercepted`);
    assert.equal(prevented, true, `entry point ${ep.id || ep.href} must prevent default navigation`);
    assert.equal(anchor.classList.contains("is-downloading"), true, "trigger must show busy state while fetching");
    assert.equal(anchor.getAttribute("aria-busy"), "true");

    // Duplicate tap while busy must still preventDefault and NOT trigger a second fetch.
    const fetchesBeforeDup = fetchCalls.length;
    let dupPrevented = false;
    assert.equal(docListeners[0].fn({
      target: anchor, button: 0, defaultPrevented: false, preventDefault() { dupPrevented = true; },
    }), true);
    assert.equal(dupPrevented, true, "duplicate tap must still call preventDefault()");
    assert.equal(fetchCalls.length, fetchesBeforeDup, "duplicate tap must not start a duplicate fetch");

    await flushMicrotasks();
    assert.equal(anchor.classList.contains("is-downloading"), false, "busy state must clear after completion");
    assert.equal(anchor.getAttribute("aria-busy"), null);
    const lastShare = shareCalls[shareCalls.length - 1];
    assert.equal(lastShare.title, ep.expectedName);
    assert.equal(lastShare.files.length, 1);
    assert.equal(lastShare.files[0].name, ep.expectedName);
    assert.equal(lastShare.files[0].type, ep.expectedMime);
    assert.equal(fetchCalls[fetchCalls.length - 1].opts.credentials, "same-origin");
  }
  assert.equal(openCalls.length, 0, "successful Web Share must not open fallback tab");
  assert.equal(toastContainer.children.length, 0, "successful Web Share must not show error toasts");

  // 5. Client-generated Blob download via triggerSafeDownload.
  const fetchesBeforeBlob = fetchCalls.length;
  const blobRes = await triggerSafeDownload({
    blob: new Blob(["# Client Markdown\n"], { type: "text/markdown" }),
    filename: "client-export.md",
    mimeType: "text/markdown",
  });
  assert.equal(blobRes.status, "shared");
  assert.equal(fetchCalls.length, fetchesBeforeBlob, "blob download must not call fetch()");
  assert.equal(shareCalls[shareCalls.length - 1].files[0].name, "client-export.md");
  assert.equal(shareCalls[shareCalls.length - 1].files[0].type, "text/markdown");

  // 6. AbortError (user cancels Share Sheet) is silently ignored.
  nextShareBehavior = async () => {
    const err = new Error("Share canceled");
    err.name = "AbortError";
    throw err;
  };
  const abortRes = await downloadInStandalonePwa({
    url: "https://terrace.example/api/projects/p1/uploads/img1?download=1",
    filename: "designer_spec_sheet.png",
  });
  assert.equal(abortRes.status, "aborted");
  assert.equal(toastContainer.children.length, 0, "AbortError must not display any toast");
  assert.equal(openCalls.length, 0, "AbortError must not trigger window.open fallback");

  // 7. NotAllowedError (expired user gesture after slow fetch) shows one-tap Save/Share recovery toast.
  i18n.setLang("zh");
  nextShareBehavior = async () => {
    const err = new Error("User activation expired");
    err.name = "NotAllowedError";
    throw err;
  };
  const readyRes = await downloadInStandalonePwa({
    url: "https://terrace.example/api/projects/p1/uploads/img1?download=1",
    filename: "designer_spec_sheet.png",
  });
  assert.equal(readyRes.status, "ready");
  assert.equal(openCalls.length, 0, "NotAllowedError must not trigger top-level navigation or window.open");
  assert.equal(toastContainer.children.length, 1);
  const readyToast = toastContainer.children[0];
  assert.equal(readyToast.classList.contains("toast-download-ready"), true);
  assert.equal(readyToast.children[0].textContent, "已准备好保存 designer_spec_sheet.png");
  const actionBtn = readyToast.children[1].children[0];
  assert.equal(actionBtn.textContent, "保存 / 分享");

  // Tapping "Save / Share" invokes navigator.share immediately with in-memory File and ZERO re-fetches!
  const fetchesBeforeTap = fetchCalls.length;
  const sharesBeforeTap = shareCalls.length;
  actionBtn.click();
  await flushMicrotasks();
  assert.equal(fetchCalls.length, fetchesBeforeTap, "one-tap Save/Share must NOT re-fetch the file");
  assert.equal(shareCalls.length, sharesBeforeTap + 1);
  assert.equal(shareCalls[shareCalls.length - 1].files[0].name, "designer_spec_sheet.png");
  assert.equal(shareCalls[shareCalls.length - 1].files[0].type, "image/png");
  assert.equal(toastContainer.children.length, 0, "ready toast must dismiss after sharing");

  // Dismiss button cleans up toast and drops File reference without sharing.
  i18n.setLang("en");
  nextShareBehavior = async () => {
    const err = new Error("User activation expired");
    err.name = "NotAllowedError";
    throw err;
  };
  await downloadInStandalonePwa({
    url: "https://terrace.example/api/projects/p1/uploads/doc1?download=1",
    filename: "notes.txt",
  });
  assert.equal(toastContainer.children.length, 1);
  assert.equal(toastContainer.children[0].children[0].textContent, "Ready to save notes.txt");
  const dismissBtn = toastContainer.children[0].children[1].children[1];
  const sharesBeforeDismiss = shareCalls.length;
  dismissBtn.click();
  assert.equal(toastContainer.children.length, 0);
  assert.equal(shareCalls.length, sharesBeforeDismiss);

  // 8. canShare({ files }) === false falls back to SFSafariViewController via window.open(..., "_blank", "noopener,noreferrer").
  canShareResult = false;
  const unsupportedRes = await downloadInStandalonePwa({
    url: "https://terrace.example/api/projects/p1/files/raw?path=spec.pdf&download=1",
    filename: "spec.pdf",
  });
  assert.equal(unsupportedRes.status, "fallback");
  assert.equal(unsupportedRes.method, "blank");
  assert.deepEqual(openCalls[openCalls.length - 1], [
    "https://terrace.example/api/projects/p1/files/raw?path=spec.pdf&download=1",
    "_blank",
    "noopener,noreferrer",
  ]);

  // 9. Missing navigator.canShare falls back synchronously to window.open(..., "_blank", "noopener,noreferrer") without fetch.
  const fetchesBeforeNoShare = fetchCalls.length;
  sandbox.window.navigator.canShare = undefined;
  const noShareRes = await downloadInStandalonePwa({
    url: "https://terrace.example/api/projects/p1/library/lib1/download",
    filename: "report.png",
  });
  assert.equal(noShareRes.status, "fallback");
  assert.equal(fetchCalls.length, fetchesBeforeNoShare, "missing canShare should open SFSafariViewController immediately without fetching");
  assert.deepEqual(openCalls[openCalls.length - 1], [
    "https://terrace.example/api/projects/p1/library/lib1/download",
    "_blank",
    "noopener,noreferrer",
  ]);

  // 10. HTTP error during fetch shows error toast and never navigates top-level.
  sandbox.window.navigator.canShare = () => true;
  canShareResult = true;
  const failRes = await downloadInStandalonePwa({
    url: "https://terrace.example/api/projects/p1/uploads/missing?download=1",
    filename: "missing.png",
  });
  assert.equal(failRes.status, "error");
  assert.equal(toastContainer.children.length, 1);
  assert.equal(toastContainer.children[0].textContent, "Download failed: HTTP 404");
}

run().catch((err) => { console.error(err); process.exit(1); });
""")

    def test_viewport_resize_clears_inflight_bottom_jump_and_snaps_to_bottom(self) -> None:
        self.run_frontend_node(r"""
const scrollCalls = [];
const box = {
  scrollTop: 1473,
  scrollHeight: 2371,
  clientHeight: 548,
  scrollTo(opts) {
    scrollCalls.push(opts);
  },
  querySelector: () => null,
};
const btn = { classList: { toggle() {} } };
const wrap = { classList: { contains: () => false }, offsetHeight: 80, style: {} };
const input = { classList: { contains: () => false }, value: "", style: {}, scrollTop: 0, scrollHeight: 40, clientHeight: 40 };
const pane = {
  root: { hidden: false },
  activeThreadId: "thr_1",
  stickToBottom: true,
  lastMessageScrollTop: 1473,
  messageJumpTarget: 1541,
  messageJumpKind: "bottom",
  messageJumpTimer: null,
  el(id) {
    if (id === "messages-container") return box;
    if (id === "composer-wrap") return wrap;
    if (id === "composer-input") return input;
    if (id === "btn-scroll-bottom") return btn;
    return { classList: { toggle() {}, contains: () => false } };
  },
};

// 1. Streaming content growth during an in-flight bottom smooth arrival retargets the jump to the latest maxTop.
syncMessageBottom(pane, box);
assert.equal(pane.messageJumpTarget, 1823, "in-flight bottom smooth jump should retarget when maxTop grows");
assert.equal(scrollCalls.length, 1);
assert.equal(scrollCalls[0].top, 1823);

// 2. A viewport resize (e.g. visualViewport keyboard open/dismiss) must clear an in-flight bottom jump and snap immediately.
resizeComposerInput(pane, { viewportChanged: true });
assert.equal(pane.messageJumpTarget, null, "viewport resize should clear stale in-flight bottom jump");
assert.equal(box.scrollTop, 2371, "viewport resize should snap scrollTop to latest bottom");
assert.equal(pane.lastMessageScrollTop, 2371);

// 3. Divider jumps (messageJumpKind === 'divider') must NOT be clobbered by viewport resizes.
box.scrollTop = 900;
pane.stickToBottom = false;
pane.messageJumpTarget = 1200;
pane.messageJumpKind = "divider";
resizeComposerInput(pane, { viewportChanged: true });
assert.equal(pane.messageJumpTarget, 1200, "divider jump should remain intact on viewport resize");
assert.equal(box.scrollTop, 900);
clearMessageJump(pane);
""")

    def test_viewport_resize_snap_marks_unread_bottom_jump_read(self) -> None:
        self.run_frontend_node(r"""
const readCalls = [];
sandbox.fetch = async (url, opts = {}) => {
  readCalls.push({ url: String(url), method: opts.method || "GET", body: opts.body ? JSON.parse(opts.body) : null });
  return {
    ok: true,
    status: 200,
    headers: { get: () => "application/json" },
    json: async () => ({
      thread: {
        id: "thr_unread",
        last_read_message_id: "m3",
        unread_count: 0,
        read_watermark_set: true,
        read_watermark_manual: false,
      },
    }),
    text: async () => "{}",
  };
};
sandbox.document.visibilityState = "visible";

const makeScrollBox = (top, height, clientHeight) => {
  let scrollTop = top;
  return {
    scrollHeight: height,
    clientHeight,
    get scrollTop() { return scrollTop; },
    set scrollTop(v) { scrollTop = Math.max(0, Math.min(this.scrollHeight - this.clientHeight, v)); },
    scrollTo() {},
    querySelector: () => null,
  };
};

const setupUnreadPane = (threadId) => {
  const box = makeScrollBox(295, 2524, 717);
  const btn = { classList: { toggle() {} } };
  const wrap = { classList: { contains: () => false }, offsetHeight: 80, style: {} };
  const input = { classList: { contains: () => false }, value: "", style: {}, scrollTop: 0, scrollHeight: 40, clientHeight: 40 };
  const plan = { classList: { contains: (c) => c === "hidden" } };
  state.threads = [{
    id: threadId,
    role: "worker",
    status: "active",
    last_read_message_id: "m1",
    unread_count: 2,
    read_watermark_set: true,
  }];
  state.messagesByThread[threadId] = [
    { id: "m1", role: "assistant", status: "done", content: "old" },
    { id: "m2", role: "assistant", status: "done", content: "unread 1" },
    { id: "m3", role: "assistant", status: "done", content: "unread 2" },
  ];
  state.readDividerByThread[threadId] = { messageId: "m2", hold: false, manual: false, shown: true };
  state.readRequests.clear();
  const pane = {
    root: { hidden: false },
    activeThreadId: threadId,
    readVisit: { ready: true },
    stickToBottom: true,
    lastMessageScrollTop: 295,
    messageJumpTarget: 1807,
    messageJumpKind: "bottom",
    messageJumpTimer: null,
    pendingMessageSend: null,
    el(id) {
      if (id === "messages-container") return box;
      if (id === "composer-wrap") return wrap;
      if (id === "composer-input") return input;
      if (id === "btn-scroll-bottom") return btn;
      if (id === "worker-plan") return plan;
      return { classList: { toggle() {}, contains: () => true }, style: {} };
    },
  };
  return { pane, box };
};

// 1. Viewport resize snapping an in-flight bottom jump must still mark the unread thread read.
{
  readCalls.length = 0;
  const { pane, box } = setupUnreadPane("thr_unread");
  resizeComposerInput(pane, { viewportChanged: true });
  assert.equal(pane.messageJumpTarget, null);
  assert.equal(box.scrollTop, 1807);
  assert.equal(readCalls.length, 1, "viewport resize snapping an in-flight bottom jump must call /read");
  assert.equal(readCalls[0].url, "/api/threads/thr_unread/read");
  assert.deepEqual(readCalls[0].body, { message_id: "m3", force: false });
}

// 2. Suppressed states (divider.hold or pendingMessageSend.historyBeforeSend) still block auto-read.
{
  readCalls.length = 0;
  const { pane } = setupUnreadPane("thr_unread");
  state.readDividerByThread.thr_unread.hold = true;
  resizeComposerInput(pane, { viewportChanged: true });
  assert.equal(readCalls.length, 0, "divider.hold must still suppress auto-read on resize snap");
}
{
  readCalls.length = 0;
  const { pane } = setupUnreadPane("thr_unread");
  pane.pendingMessageSend = { historyBeforeSend: { stick: false } };
  resizeComposerInput(pane, { viewportChanged: true });
  assert.equal(readCalls.length, 0, "pending history send must still suppress auto-read on resize snap");
}

// 3. Reduced-motion fallback in syncMessageBottom clearing an in-flight bottom jump must also mark read.
{
  readCalls.length = 0;
  const { pane, box } = setupUnreadPane("thr_unread");
  sandbox.window.matchMedia = () => ({ matches: true });
  box.scrollHeight = 2600;
  syncMessageBottom(pane, box);
  assert.equal(pane.messageJumpTarget, null);
  assert.equal(box.scrollTop, 1883);
  assert.equal(readCalls.length, 1, "reduced-motion syncMessageBottom snap must mark unread thread read");
  sandbox.window.matchMedia = () => ({ matches: false });
}

// 4. Desktop focusout 500ms fallback timer with an unchanged viewport must NOT abort an in-flight smooth jump,
//    while an actual visualViewport height change (e.g. mobile keyboard) snaps and marks read.
{
  readCalls.length = 0;
  const { pane, box } = setupUnreadPane("thr_unread");
  const origWorker = conversationPanes.worker;
  const origCoord = conversationPanes.coordinator;
  conversationPanes.worker = pane;
  conversationPanes.coordinator = { root: { hidden: true }, el: () => ({ classList: { contains: () => true } }) };

  const vpListeners = new Map();
  const winListeners = new Map();
  const docListeners = new Map();
  const timers = [];
  const rafs = [];
  const addTo = (map) => (ev, fn) => { (map.get(ev) || map.set(ev, []).get(ev)).push(fn); };
  const removeFrom = (map) => (ev, fn) => {
    const arr = map.get(ev);
    if (arr) map.set(ev, arr.filter((x) => x !== fn));
  };
  const vp = { width: 1440, height: 900, offsetTop: 0, scale: 1, addEventListener: addTo(vpListeners), removeEventListener: removeFrom(vpListeners) };
  sandbox.window.visualViewport = vp;
  sandbox.window.innerWidth = 1440;
  sandbox.window.innerHeight = 900;
  sandbox.window.scrollX = 0;
  sandbox.window.scrollY = 0;
  sandbox.window.scrollTo = () => {};
  sandbox.window.addEventListener = addTo(winListeners);
  sandbox.window.removeEventListener = removeFrom(winListeners);
  sandbox.document.addEventListener = addTo(docListeners);
  sandbox.document.removeEventListener = removeFrom(docListeners);
  sandbox.document.documentElement = {
    style: { setProperty() {}, removeProperty() {} },
    toggleAttribute() {},
    removeAttribute() {},
  };
  const origSetTimeout = sandbox.setTimeout;
  const origClearTimeout = sandbox.clearTimeout;
  sandbox.requestAnimationFrame = (fn) => { rafs.push(fn); return rafs.length; };
  sandbox.cancelAnimationFrame = () => {};
  sandbox.setTimeout = (fn, ms) => { timers.push({ fn, ms, cleared: false }); return timers.length; };
  sandbox.clearTimeout = (id) => { if (timers[id - 1]) timers[id - 1].cleared = true; };

  try {
    pane.messageJumpTarget = null;
    wireConversationViewport();
    // Now start an in-flight bottom jump on the unread worker pane.
    pane.stickToBottom = true;
    pane.messageJumpTarget = 1807;
    pane.messageJumpKind = "bottom";
    box.scrollTop = 295;
    pane.lastMessageScrollTop = 295;
    state.readRequests.clear();
    readCalls.length = 0;

    // Simulate focusout on #composer-input (same 1440x900 desktop viewport).
    for (const fn of docListeners.get("focusout") || []) {
      fn({ target: { matches: (sel) => sel.includes(".composer-input") } });
    }
    for (const fn of rafs.splice(0)) fn();
    for (const t of timers.splice(0)) { if (!t.cleared) t.fn(); }
    assert.equal(pane.messageJumpTarget, 1807, "unchanged desktop focusout timer must not cancel an in-flight smooth jump");
    assert.equal(box.scrollTop, 295);

    // Now simulate an actual visualViewport height change (e.g. mobile keyboard dismissing).
    vp.height = 600;
    for (const fn of docListeners.get("focusout") || []) {
      fn({ target: { matches: (sel) => sel.includes(".composer-input") } });
    }
    for (const fn of rafs.splice(0)) fn();
    for (const t of timers.splice(0)) { if (!t.cleared) t.fn(); }
    assert.equal(pane.messageJumpTarget, null, "actual viewport change must finalize the in-flight bottom jump");
    assert.equal(box.scrollTop, 1807);
    assert.equal(readCalls.length, 1, "actual viewport change finalizing bottom jump must mark unread thread read");
  } finally {
    sandbox.setTimeout = origSetTimeout;
    sandbox.clearTimeout = origClearTimeout;
    conversationPanes.worker = origWorker;
    conversationPanes.coordinator = origCoord;
  }
}
""")

    def test_pipeline_settings_permissions_and_overview_fallback(self):
        script = r"""
const fs = require("fs"), assert = require("assert/strict");
const src = fs.readFileSync("./static/app/project-settings.js", "utf8");
const begin = src.indexOf("for (const input of document.querySelectorAll(\"[data-pipeline-setting]\")");
const apply = new Function("document", "state", "project", "fresh", src.slice(begin, src.indexOf('const bridge = $("pp-bridge")', begin)));
const input = {dataset:{pipelineSetting:"allow_pipeline_checks"}};
for (const approvalDecisions of [false,true]) {
  apply({querySelectorAll:()=>[input]}, {approvalDecisions}, {allow_pipeline_checks:true}, true);
  assert.equal(input.disabled, !approvalDecisions);
  assert.equal(input.checked, true);
}
const tasks = fs.readFileSync("./static/app/tasks-view.js", "utf8");
const view = {requestSeq:0};
const refresh = new Function("tasksViewState","state","apiJson","isTasksViewOpen","$","clearTasksOverviewRefreshTimers","tr",
  tasks.slice(tasks.indexOf("async function refreshTasksOverview("),tasks.indexOf("function scheduleTasksOverviewRefresh(")) +
  "return refreshTasksOverview;")(view,{activeProjectId:"missing"},async url=>{
    if (url === "/api/overview/tasks") return {running:[{thread_id:"live"}]};
    throw new Error("404");
  },()=>false,()=>null,()=>{},()=>"failed");
refresh().then(()=>{
  assert.equal(view.error,"");
  assert.equal(view.data.running[0].thread_id,"live");
  assert.deepEqual(view.data.pipelines,[]);
});
"""
        subprocess.run(["node", "-e", script], check=True, cwd=APP_ROOT)

    def test_project_task_evidence_uses_safe_dom(self):
        script = r"""
const fs = require("fs"), assert = require("assert/strict"), i18n = require("./static/i18n.js");
const src = fs.readFileSync("./static/app/tasks-view.js", "utf8");
const element = tag => ({
  tag, dataset: {}, children: [], setAttribute() {}, classList: { toggle() {} },
  append(child) { this.children.push(child); }, replaceChildren(...items) { this.children = items; },
  querySelectorAll() { return []; }, set innerHTML(value) { throw new Error("unsafe HTML"); }
});
const list = element("div");
const render = new Function("$", "tr", "document", src.slice(src.indexOf("function renderProjectTasks("),
  src.indexOf("function renderTasksView(")) + "return renderProjectTasks;")(() => list, i18n.t, {createElement: element});
for (const lang of ["en","zh"]) {
  i18n.setLang(lang);
  render([{id:"task", state:"blocked", title:"<script>", stage:"conflict_radar", attempts:[
    {stage:"independent_review", state:"failed", result:{findings:[{path:"file",line:2,summary:"<img>"}]}},
    {stage:"conflict_radar", state:"failed", result:{status:"overlap",paths:["one"]}},
  ]}]);
  const result = JSON.stringify(list);
  assert.ok(result.includes("<img>") && result.includes("resume") && result.includes("one"));
  assert.ok(result.includes(lang === "zh" ? "审查意见" : "Review findings"));
  for (const [round, thread, canResume] of [[0, "", true], [1, "w", false], [1, "", false]]) {
    render([{id:"task", state:"blocked", generation:1, title:"Repair", stage:"fix", fix_round:round, max_fix_rounds:2,
      attempts:[{generation:1, stage:"fix", round:1, thread_id:thread, state:"interrupted"}]}]);
    assert.equal(JSON.stringify(list).includes("resume"), canResume);
  }
}
"""
        subprocess.run(["node", "-e", script], check=True, cwd=APP_ROOT)

    def test_guardrail_notice_and_tasks_card(self):
        self.run_frontend_node(r"""
state.approvalDecisions = true;
const card = win.helpers.renderNeedsYouCard({
  project_id: "p", thread_id: "t", request_id: "incident", kind: "guardrail", action: "thread_tokens",
}, {});
assert.equal((card.match(/role="listitem"/g) || []).length, 1);
assert.ok(card.includes("data-guard-resume"));
""")
        script = r"""
const fs = require("fs"), assert = require("assert/strict"), i18n = require("./static/i18n.js");
const src = fs.readFileSync("./static/app/format.js", "utf8");
const render = new Function("tr", src.slice(src.indexOf("function runtimeNotice("), src.indexOf("export {")) + "return runtimeNotice;")(i18n.t);
for (const lang of ["en","zh"]) {
  i18n.setLang(lang);
  for (const reason of ["", undefined, "guardrail"]) {
    const text = render({reason, guardrail:{kind:"thread_tokens"}});
    assert.match(text, lang === "zh" ? /对话已达到 token 上限/ : /Thread token limit reached/);
    assert.doesNotMatch(text, /quota\.|Jan 1|1970|Invalid Date/);
  }
}
"""
        subprocess.run(["node", "-e", script], check=True, cwd=APP_ROOT)

    def test_tasks_overview_scopes_colors_to_each_card(self) -> None:
        self.run_frontend_node(r"""
state.projects = [
  { id: "active", theme_color: "crimson" },
  { id: "live", theme_color: "mint" },
  { id: "auto", theme_color: "" },
  { id: "cached" },
];
state.activeProjectId = "active";
const stored = { auto: "blue", cached: "pine" };
for (const render of [win.helpers.renderNeedsYouCard, win.helpers.renderRunningCard, win.helpers.renderRecentDoneCard]) {
  for (const [id, snapshot, expected, paired] of [
    ["live", "blue", "mint", true],
    ["auto", "blue", "stone", false],
    ["cached", "", "pine", false],
    ["other", "#FF6600", "#ff6600", true],
    ["unset", "", "stone", false],
    ["invalid", 'blue" onclick="bad()', "stone", false],
  ]) {
    const html = render({ project_id: id, project_theme_color: snapshot, thread_id: "t", kind: "review" }, stored);
    const button = html.slice(0, html.indexOf(">"));
    assert.ok(button.includes('data-project-color="' + expected + '"'), button);
    assert.equal(button.includes("data-accent-pair"), paired, button);
    assert.equal(button.includes("--accent-light:") && button.includes("--accent-dark:"), paired, button);
    assert.ok(!html.includes("onclick="), html);
  }
}
""")

    def test_tasks_overview_markup_css_i18n_and_logic(self) -> None:
        html = (STATIC_ROOT / "index.html").read_text(encoding="utf-8")
        css = frontend_source("css")
        i18n_src = (STATIC_ROOT / "i18n.js").read_text(encoding="utf-8")
        js = (STATIC_ROOT / "app" / "tasks-view.js").read_text(encoding="utf-8")
        docs = (APP_ROOT / "docs" / "frontend-modules.md").read_text(encoding="utf-8")

        self.assertIn('id="btn-sidebar-tasks"', html)
        self.assertIn('aria-controls="modal-tasks"', html)
        self.assertIn('id="modal-tasks"', html)
        self.assertIn('"./static/app/tasks-view.js": "./static/app/tasks-view.js?v=78"', html)
        self.assertIn("| `tasks-view.js` |", docs)
        for cls in (".tasks-card", ".tasks-item-attention", ".tasks-plan-track", ".sidebar-tasks-badges"):
            self.assertIn(cls, css)
        for key in (
            "tasks.title", "tasks.modalTitle", "tasks.needsYouHeading", "tasks.runningHeading",
            "tasks.recentHeading", "tasks.openAndReview", "tasks.allClearTitle",
            "tasks.kind.authorization", "tasks.kind.clarification", "tasks.status.done",
        ):
            self.assertEqual(i18n_src.count(f'"{key}":'), 2, f"{key} must have EN and ZH entries")
        self.assertIn("openAttentionThread", js)
        self.assertIn("openCrossProjectThread", js)

        # Verify sidebar single-source counts, XSS escaping, and shortcut guard in Node.
        self.run_frontend_node(r"""
state.projects = [
  { id: "p1", name: "Harbor", needs_input_count: 2, running_count: 1 },
  { id: "p2", name: "Lantern", needs_input_count: 1, running_count: 3 },
];
assert.deepEqual({ ...win.helpers.computeSidebarTasksCounts() }, { needsYou: 3, running: 4 });
assert.deepEqual({ ...win.helpers.computeSidebarTasksCounts({ needs_you: 0, running: 99 }) }, { needsYou: 3, running: 4 });

const xssApproval = win.helpers.renderNeedsYouCard({
  project_id: "p1", project_name: "<img src=x onerror=alert(1)>", thread_id: "thr_1",
  thread_title: "Deploy <script>bad()</script>", thread_role: "coordinator", request_id: "req_1",
  kind: "authorization", question: "Approve", created_at: "2026-12-16T08:00:00Z",
  approval: {
    action: "Push <tag>", target: "origin/main", risk: "high", scope: "once", alternative: "Keep local",
  },
}, {});
assert.ok(!xssApproval.includes("<img ") && !xssApproval.includes("<script>"), "needs_you card must escape HTML");
assert.ok(xssApproval.includes("&lt;img src=x onerror=alert(1)&gt;"));
assert.ok(xssApproval.includes('data-risk="high"'));

const runCard = win.helpers.renderRunningCard({
  project_id: "p2", project_name: "Lantern", thread_id: "thr_2", thread_title: "Audit indexes",
  thread_role: "worker", driver: "codex", model: "gpt-5", current_tool: "read",
  plan_progress: { done: 2, total: 4, current_step: "Inspect <plan>" }, updated_at: "2026-12-16T08:00:00Z",
}, {});
assert.ok(runCard.includes("width:50%"));
assert.ok(runCard.includes("Inspect &lt;plan&gt;"));
assert.ok(runCard.includes('class="work-orb-svg"'));

let keydown, modalTasksOpen = false, dialogOpen = false, typingTarget = false;
let toggled = 0;
const makeTarget = () => ({
  addEventListener() {},
  closest: (sel) => {
    if (sel === "#notes-pane") return false;
    if (sel.includes("textarea")) return typingTarget ? {} : null;
    return null;
  },
});
sandbox.document.addEventListener = (type, handler) => { if (type === "keydown") keydown = handler; };
sandbox.document.querySelector = (sel) => (sel === "dialog[open]" && dialogOpen ? {} : null);
sandbox.document.querySelectorAll = (sel) => {
  if (sel === ".modal-backdrop:not(.hidden)") return modalTasksOpen ? [{ id: "modal-tasks" }] : [];
  return [];
};
sandbox.document.getElementById = (id) => {
  if (id === "runtime-dialog") return { open: false };
  if (id === "modal-terrace-settings") return { open: false };
  if (id === "modal-tasks") return {
    classList: {
      contains: (c) => c === "hidden" ? !modalTasksOpen : false,
      add: () => { modalTasksOpen = false; toggled++; },
      remove: () => { modalTasksOpen = true; toggled++; },
    },
    querySelector: () => ({ focus() {} }),
  };
  return makeTarget();
};
win.helpers.wireShortcutEvents();
const pressTasks = (overrides = {}) => {
  let prevented = false;
  keydown({
    target: makeTarget(), ctrlKey: true, shiftKey: true, altKey: false, metaKey: false,
    key: "K", preventDefault() { prevented = true; }, ...overrides,
  });
  return prevented;
};
typingTarget = true;
assert.equal(pressTasks(), false, "editable target must block Ctrl+Shift+K");
typingTarget = false;
dialogOpen = true;
assert.equal(pressTasks(), false, "open dialog must block Ctrl+Shift+K");
dialogOpen = false;
assert.equal(pressTasks({ ctrlKey: true, metaKey: true }), false, "both ctrl+meta must be ignored");
assert.equal(toggled, 0);
""")

        # Verify sidebar badge single source of truth and WS refresh debounce + 1s max-wait cap.
        self.run_frontend_node(r"""
state.projects = [
  { id: "p1", name: "Harbor", needs_input_count: 2, running_count: 1 },
  { id: "p2", name: "Lantern", needs_input_count: 1, running_count: 3 },
];
const makeEl = (hidden = false) => {
  const classes = new Set(hidden ? ["hidden"] : []);
  return {
    innerHTML: "",
    textContent: "",
    disabled: false,
    open: false,
    classList: {
      contains: (c) => classes.has(c),
      add: (c) => classes.add(c),
      remove: (c) => classes.delete(c),
      toggle: (c, force) => {
        if (force === undefined) {
          if (classes.has(c)) classes.delete(c);
          else classes.add(c);
        } else if (force) classes.add(c);
        else classes.delete(c);
      },
    },
    replaceChildren() { this.innerHTML = ""; this.textContent = ""; },
    querySelector: () => ({ focus() {} }),
  };
};
const dom = {
  "modal-tasks": makeEl(false),
  "btn-sidebar-tasks": makeEl(false),
  "sidebar-tasks-badges": makeEl(true),
  "sidebar-tasks-kbd": makeEl(false),
  "btn-tasks-refresh": makeEl(false),
  "tasks-modal-summary": makeEl(false),
  "tasks-status": makeEl(true),
  "tasks-error": makeEl(true),
  "tasks-error-text": makeEl(false),
  "tasks-clear-banner": makeEl(true),
  "tasks-section-needs-you": makeEl(true),
  "tasks-needs-you-list": makeEl(false),
  "tasks-needs-you-count": makeEl(false),
  "tasks-section-running": makeEl(true),
  "tasks-running-list": makeEl(false),
  "tasks-running-count": makeEl(false),
  "tasks-section-recent": makeEl(true),
  "tasks-recent-details": makeEl(false),
  "tasks-recent-list": makeEl(false),
  "tasks-recent-count": makeEl(false),
  "tasks-empty": makeEl(true),
};
sandbox.document.getElementById = (id) => dom[id] || null;
sandbox.AbortController = AbortController;
let fetchCount = 0;
sandbox.fetch = async (url) => {
  assert.equal(url, "/api/overview/tasks");
  fetchCount++;
  return {
    ok: true,
    status: 200,
    statusText: "OK",
    async json() {
      return {
        needs_you: [{ project_id: "p1", project_name: "Harbor", thread_id: "t1", thread_title: "Coord", thread_role: "coordinator", request_id: "r1", kind: "clarification", question: "Ship?" }],
        running: [
          { project_id: "p1", project_name: "Harbor", thread_id: "t2", thread_title: "Run A", thread_role: "coordinator", driver: "codex", model: "gpt-5" },
          { project_id: "p2", project_name: "Lantern", thread_id: "t3", thread_title: "Run B", thread_role: "worker", driver: "codex", model: "gpt-5" },
        ],
        recent_done: [],
        counts: { needs_you: 1, running: 2, recent_done: 0 },
      };
    },
  };
};

win.helpers.renderTasksSidebarBadges();
const sidebarSnapshot = dom["sidebar-tasks-badges"].innerHTML;
assert.ok(sidebarSnapshot.includes(">3<") && sidebarSnapshot.includes(">4<"));

let now = 0, nextTimerId = 1;
const timers = new Map();
sandbox.setTimeout = (fn, ms) => {
  const id = nextTimerId++;
  timers.set(id, { fn, at: now + Math.max(0, Number(ms) || 0) });
  return id;
};
sandbox.clearTimeout = (id) => { timers.delete(id); };
const advance = (ms) => {
  const target = now + ms;
  while (true) {
    let earliestId = null, earliestAt = Infinity;
    for (const [id, entry] of timers.entries()) {
      if (entry.at <= target && entry.at < earliestAt) {
        earliestAt = entry.at;
        earliestId = id;
      }
    }
    if (earliestId === null) break;
    const entry = timers.get(earliestId);
    timers.delete(earliestId);
    now = entry.at;
    entry.fn();
  }
  now = target;
};

let completed = false;
(async () => {
  await win.helpers.refreshTasksOverview({ silent: false });
  assert.equal(fetchCount, 1);
  assert.equal(dom["sidebar-tasks-badges"].innerHTML, sidebarSnapshot, "refreshTasksOverview must not overwrite sidebar badge");
  assert.equal(dom["tasks-needs-you-count"].textContent, "1");
  assert.equal(dom["tasks-running-count"].textContent, "2");
  assert.equal(dom["tasks-recent-count"].textContent, "0");

  // Single event flushes once at 250ms and clears the max-wait timer.
  win.helpers.scheduleTasksOverviewRefresh();
  assert.equal(timers.size, 2);
  advance(249);
  assert.equal(fetchCount, 1);
  advance(1);
  assert.equal(fetchCount, 2);
  assert.equal(timers.size, 0);
  advance(1000);
  assert.equal(fetchCount, 2);

  // Continuous event burst every 150ms must not starve refreshes beyond the 1000ms max-wait ceiling.
  win.helpers.scheduleTasksOverviewRefresh();
  for (let step = 0; step < 6; step++) {
    advance(150);
    assert.equal(fetchCount, 2, `should stay debounced at ${(step + 1) * 150}ms`);
    win.helpers.scheduleTasksOverviewRefresh();
  }
  advance(100); // t = 1000ms since first burst event
  assert.equal(fetchCount, 3, "max-wait cap must fire at 1000ms during continuous burst");
  assert.equal(timers.size, 0);

  // Closing the modal cancels both the trailing debounce timer and the max-wait timer.
  win.helpers.scheduleTasksOverviewRefresh();
  assert.equal(timers.size, 2);
  win.helpers.onCloseTasksModal({ restoreFocus: false });
  assert.equal(timers.size, 0);
  advance(2000);
  assert.equal(fetchCount, 3);
  completed = true;
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
process.on("beforeExit", () => { assert.equal(completed, true, "async tasks-view assertions must complete"); });
""")


class TestWebPushFrontend(unittest.TestCase):
    """The service worker and the push module's browser-facing helpers."""

    def run_node(self, script: str, *args: str) -> str:
        res = subprocess.run(["node", "-e", script, *args], capture_output=True, text=True, cwd=APP_ROOT)
        self.assertEqual(res.returncode, 0, res.stderr)
        return res.stdout

    def test_service_worker_shows_and_routes_notifications(self) -> None:
        script = r"""
const assert = require("assert");
const fs = require("fs");
const vm = require("vm");
const src = fs.readFileSync(process.argv[1], "utf8");
const scope = "https://terrace.example.test/instance/";
const listeners = {};
const shown = [];
const closed = [];
const fetches = [];
const posted = [];
let windows = [];
let opened = [];
const subscribed = [];
const registration = {
  scope,
  pushManager: {
    async subscribe(options) {
      const sub = { endpoint: "https://web.push.apple.com/QResubscribed", options, unsubscribed: false,
        async unsubscribe() { this.unsubscribed = true; },
        toJSON() { return { endpoint: this.endpoint, keys: { p256dh: "BKey", auth: "auth" } }; } };
      subscribed.push(sub);
      return sub;
    },
  },
  async showNotification(title, options) { shown.push({ title, options }); },
  async getNotifications({ tag } = {}) {
    return shown.filter((n) => !tag || n.options.tag === tag).map((n) => ({ ...n, close() { closed.push(n.options.tag); } }));
  },
};
const self = {
  registration, location: new URL(scope + "sw.js"),
  addEventListener(type, fn) { (listeners[type] ||= []).push(fn); },
  skipWaiting() {},
  clients: {
    async claim() {},
    async matchAll() { return windows; },
    async openWindow(url) { opened.push(url); },
  },
};
// The receipt lands after a delay, so the click must wait for it.
const bodies = [];
let fetchStatus = 200;
const fetch = (url, options) => new Promise((resolve) => setTimeout(() => {
  fetches.push([String(url), options.method]);
  bodies.push(options.body);
  resolve({ status: fetchStatus });
}, 20));
vm.runInNewContext(src, { self, URL, console, fetch });
assert.deepStrictEqual(Object.keys(listeners).sort(),
  ["activate", "install", "notificationclick", "push", "pushsubscriptionchange"], "no fetch handler");

async function dispatch(type, event) {
  let wait = Promise.resolve();
  event.waitUntil = (p) => { wait = p; };
  for (const fn of listeners[type]) fn(event);
  await wait;
}
const pushEvent = (data) => ({ data: { json() { if (data instanceof Error) throw data; return data; } } });

(async () => {
  await dispatch("push", pushEvent({
    v: 1, type: "ask", id: "ntf_1", title: "Example project · Example thread", body: "May I run the example job?",
    tag: "terrace:thr_example1", url: "./?project=proj_example1#thread/thr_example1",
    project_id: "proj_example1", thread_id: "thr_example1", request_id: "req_example1",
  }));
  assert.strictEqual(shown.length, 1);
  assert.strictEqual(shown[0].title, "Example project · Example thread");
  assert.strictEqual(shown[0].options.body, "May I run the example job?");
  assert.strictEqual(shown[0].options.tag, "terrace:thr_example1");
  assert.strictEqual(shown[0].options.renotify, true);
  assert.strictEqual(shown[0].options.data.url, scope + "?project=proj_example1#thread/thr_example1");
  assert.strictEqual(shown[0].options.data.request_id, "req_example1");

  // A retirement closes the shown ask and replaces it quietly.
  await dispatch("push", pushEvent({ v: 1, type: "resolved", title: "Example project · Example thread", body: "Handled.",
    tag: "terrace:thr_example1", url: "./?project=proj_example1#thread/thr_example1" }));
  assert.deepStrictEqual(closed, ["terrace:thr_example1"]);
  assert.strictEqual(shown[1].options.silent, true);
  assert.strictEqual(shown[1].options.tag, "terrace:thr_example1");

  // Unreadable payloads still show something, and foreign URLs never open.
  await dispatch("push", pushEvent(new Error("not json")));
  assert.strictEqual(shown[2].title, "Terrace");
  assert.strictEqual(shown[2].options.data.url, scope);
  await dispatch("push", pushEvent({ type: "ask", title: "x", url: "https://elsewhere.example.test/phish" }));
  assert.strictEqual(shown[3].options.data.url, scope);
  await dispatch("push", pushEvent({ type: "ask", title: "x", url: "../other-instance/" }));
  assert.strictEqual(shown[4].options.data.url, scope, "a sibling instance on the same origin is out of scope");

  // A tap with no open window opens the thread's URL and reports the tap.
  let notificationClosed = false;
  await dispatch("notificationclick", { notification: { data: shown[0].options.data, close() { notificationClosed = true; } } });
  assert.ok(notificationClosed);
  assert.deepStrictEqual(opened, [scope + "?project=proj_example1#thread/thr_example1"]);
  assert.deepStrictEqual(fetches, [[scope + "api/notify/notifications/ntf_1/opened", "POST"]]);

  // With the app open, the tap focuses it and lets the page navigate.
  let focused = false;
  windows = [
    { url: "https://terrace.example.test/other-instance/", focus() { throw new Error("wrong window"); }, postMessage() {} },
    { url: scope + "api/files/raw?path=notes.md", focus() { throw new Error("a file window has no app"); }, postMessage() {} },
    { url: scope + "#thread/thr_other1", async focus() { focused = true; }, postMessage(m) { posted.push(m); } },
  ];
  opened = [];
  await dispatch("notificationclick", { notification: { data: shown[0].options.data, close() {} } });
  assert.ok(focused);
  assert.deepStrictEqual(opened, []);
  // The message comes from the worker's realm; compare its JSON.
  assert.deepStrictEqual(JSON.parse(JSON.stringify(posted)), [{ type: "terrace.notification-open", url: scope + "?project=proj_example1#thread/thr_example1",
    project_id: "proj_example1", thread_id: "thr_example1" }]);

  // A window that refuses focus falls back to a new one, and the tap is
  // still reported.
  windows = [{ url: scope, focus() { throw new Error("not allowed to focus"); }, postMessage() { throw new Error("must not post"); } }];
  opened = [];
  fetches.length = 0;
  await dispatch("notificationclick", { notification: { data: shown[0].options.data, close() {} } });
  assert.deepStrictEqual(opened, [scope + "?project=proj_example1#thread/thr_example1"]);
  assert.deepStrictEqual(fetches, [[scope + "api/notify/notifications/ntf_1/opened", "POST"]]);

  // A rotated subscription is reported against the endpoint it replaces.
  const fresh = (endpoint) => ({ endpoint, unsubscribed: false, async unsubscribe() { this.unsubscribed = true; },
    toJSON() { return { endpoint, keys: { p256dh: "BKey", auth: "auth" } }; } });
  fetches.length = 0; bodies.length = 0;
  await dispatch("pushsubscriptionchange", { newSubscription: fresh("https://web.push.apple.com/QNew") });
  assert.deepStrictEqual(fetches, [], "nothing to match without the old endpoint");
  const rotated = fresh("https://web.push.apple.com/QNew");
  await dispatch("pushsubscriptionchange", { oldSubscription: { endpoint: "https://web.push.apple.com/QOld", options: {} }, newSubscription: rotated });
  assert.deepStrictEqual(fetches, [[scope + "api/notify/subscriptions/rotate", "POST"]]);
  assert.deepStrictEqual(JSON.parse(bodies[0]), { old_endpoint: "https://web.push.apple.com/QOld", endpoint: "https://web.push.apple.com/QNew",
    keys: { p256dh: "BKey", auth: "auth" } });
  assert.strictEqual(rotated.unsubscribed, false);
  // A device removed meanwhile stays off, browser side included.
  fetchStatus = 404;
  fetches.length = 0; bodies.length = 0;
  await dispatch("pushsubscriptionchange", { oldSubscription: { endpoint: "https://web.push.apple.com/QOld", options: { applicationServerKey: "key" } } });
  assert.strictEqual(subscribed.length, 1);
  assert.strictEqual(subscribed[0].options.applicationServerKey, "key");
  assert.strictEqual(JSON.parse(bodies[0]).endpoint, "https://web.push.apple.com/QResubscribed");
  assert.strictEqual(subscribed[0].unsubscribed, true);
  fetchStatus = 200;
  console.log("SW_OK");
})().catch((err) => { console.error(err); process.exit(1); });
"""
        out = self.run_node(script, str(STATIC_ROOT / "sw" / "sw.js"))
        self.assertIn("SW_OK", out)

    def test_push_context_key_and_gesture(self) -> None:
        """iOS offers push only in the Home Screen app, and Enable calls subscribe inside the click."""
        script = r"""
const assert = require("assert");
const fs = require("fs");
const src = fs.readFileSync(process.argv[1], "utf8");
function extractFn(name) {
  const start = src.search(new RegExp(`(?:async )?function ${name}\\(`));
  assert.notEqual(start, -1, `missing ${name}`);
  let depth = 0, i = src.indexOf("{", src.indexOf(")", start));
  for (; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}") { depth--; if (depth === 0) return src.slice(start, i + 1); }
  }
  throw new Error(`unterminated ${name}`);
}
const env = { ua: "", platform: "", touch: 0, standalone: false, secure: true, push: true };
const navigator = {
  get userAgent() { return env.ua; }, get platform() { return env.platform; }, get maxTouchPoints() { return env.touch; },
  get standalone() { return env.standalone; }, serviceWorker: {},
};
const window = {
  get isSecureContext() { return env.secure; }, get PushManager() { return env.push ? function () {} : undefined; },
  Notification: { permission: "default" },
  matchMedia: () => ({ get matches() { return env.standalone; } }),
};
const subscribeCalls = [];
const toasts = [];
const webPush = { enabled: true, registration: null, publicKey: "", busy: false, devices: [], deviceId: "" };
const tr = (key) => key;
const toast = (msg) => toasts.push(msg);
const renderWebPush = () => {};
const atob = (s) => Buffer.from(s, "base64").toString("binary");
const helpers = new Function("navigator", "window", "webPush", "tr", "toast", "renderWebPush", "atob", "subscribeCalls", `
  ${extractFn("webPushSupported")}
  ${extractFn("webPushAppleMobile")}
  ${extractFn("webPushStandalone")}
  ${extractFn("webPushContext")}
  ${extractFn("webPushKey")}
  ${extractFn("webPushSameKey")}
  ${extractFn("webPushDeviceLabel")}
  async function saveWebPushSubscription() { return { id: "push_1" }; }
  async function refreshWebPushState() {}
  ${extractFn("enableWebPush")}
  return { webPushContext, webPushKey, webPushSameKey, webPushDeviceLabel, enableWebPush };
`)(navigator, window, webPush, tr, toast, renderWebPush, atob, subscribeCalls);

const iphone = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_2 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.2 Mobile/15E148 Safari/604.1";
env.ua = iphone; env.push = false;
assert.strictEqual(helpers.webPushContext(), "home-screen", "Safari tab on iPhone");
env.standalone = true; env.push = true;
assert.strictEqual(helpers.webPushContext(), "ready", "Home Screen app on iPhone");
assert.strictEqual(helpers.webPushDeviceLabel(), "iPhone · push.homeScreenApp");
env.ua = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.2 Safari/605.1.15";
env.platform = "MacIntel"; env.touch = 5; env.standalone = false;
assert.strictEqual(helpers.webPushContext(), "home-screen", "iPadOS reports a Mac with touch");
env.touch = 0;
assert.strictEqual(helpers.webPushContext(), "ready", "Safari on a Mac");
env.ua = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0 Safari/537.36"; env.platform = "Linux x86_64";
assert.strictEqual(helpers.webPushDeviceLabel(), "Linux · Chrome");
env.secure = false;
assert.strictEqual(helpers.webPushContext(), "unsupported", "push needs a secure context");
env.secure = true;
webPush.enabled = false;
assert.strictEqual(helpers.webPushContext(), "off");
webPush.enabled = true;

const key = "BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8";
const raw = helpers.webPushKey(key);
assert.strictEqual(raw.length, 65);
assert.strictEqual(raw[0], 4);
assert.strictEqual(Buffer.from(raw).toString("base64url"), key);
const other = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4";
const subscribedWith = (k) => ({ options: { applicationServerKey: helpers.webPushKey(k).buffer } });
assert.strictEqual(helpers.webPushSameKey(subscribedWith(key), key), true);
assert.strictEqual(helpers.webPushSameKey(subscribedWith(other), key), false, "a replaced server key");
assert.strictEqual(helpers.webPushSameKey({ options: {} }, key), true, "a browser that hides the key");
assert.strictEqual(helpers.webPushSameKey(subscribedWith(key), ""), true, "no server key yet");

// Without a registration the click explains instead of failing.
helpers.enableWebPush();
assert.deepStrictEqual(toasts, ["push.notReady"]);
webPush.registration = { pushManager: { subscribe(options) { subscribeCalls.push(options); return new Promise(() => {}); } } };
webPush.publicKey = key;
helpers.enableWebPush();
assert.strictEqual(subscribeCalls.length, 1, "subscribe must be called synchronously in the click handler");
assert.strictEqual(subscribeCalls[0].userVisibleOnly, true);
assert.strictEqual(Buffer.from(subscribeCalls[0].applicationServerKey).toString("base64url"), key);
helpers.enableWebPush();
assert.strictEqual(subscribeCalls.length, 1, "a second tap while busy does nothing");

// Coming back to the app closes "handled" notifications at once and asks the
// server only about asks this tab does not know to be open.
(async () => {
  const closedTags = [];
  const apiCalls = [];
  const note = (tag, data) => ({ data, close() { closedTags.push(tag); } });
  const shownNotes = [
    note("handled", { type: "resolved", thread_id: "thr_done1" }),
    note("open", { type: "ask", thread_id: "thr_open1", request_id: "req_open1" }),
    note("stale", { type: "ask", thread_id: "thr_stale1", request_id: "req_stale1" }),
  ];
  const closeSettled = new Function("webPush", "state", "apiJson", "THREAD_ID", `
    let webPushClosing = null;
    ${extractFn("closeSettledWebPushNotifications")}
    return closeSettledWebPushNotifications;
  `)(
    { registration: { async getNotifications() { return shownNotes; } } },
    { threads: [{ id: "thr_open1", pending_request: { id: "req_open1", status: "pending" } }] },
    async (path) => { apiCalls.push(path); return { thread: { pending_request: null } }; },
    /^thr_[a-z0-9]+$/,
  );
  await closeSettled();
  assert.deepStrictEqual(closedTags, ["handled", "stale"]);
  assert.deepStrictEqual(apiCalls, ["/api/threads/thr_stale1"]);
  console.log("PUSH_HELPERS_OK");
})().catch((err) => { console.error(err); process.exit(1); });
"""
        out = self.run_node(script, str(STATIC_ROOT / "app" / "push.js"))
        self.assertIn("PUSH_HELPERS_OK", out)

    def test_push_markup_and_strings(self) -> None:
        html = (STATIC_ROOT / "index.html").read_text(encoding="utf-8")
        self.assertRegex(html, r'<button id="settings-tab-notifications" class="settings-tab hidden"[^>]*aria-controls="settings-notifications"')
        modal = html.split('<section id="settings-notifications"', 1)[1].split("</section>", 1)[0]
        for element in ("push-status", "btn-push-enable", "btn-push-disable", "btn-push-test", "btn-push-test-later", "push-devices"):
            self.assertIn(f'id="{element}"', modal)
        # .project-pin-setting sets display, so the field hides by class, not the hidden attribute.
        self.assertRegex(html, r'<label id="pp-push-field" class="project-pin-setting hidden">\s*<input type="checkbox" id="pp-push-muted" />')
        i18n = (STATIC_ROOT / "i18n.js").read_text(encoding="utf-8")
        keys = set(re.findall(r'tr\("(push\.[A-Za-z]+)"', (STATIC_ROOT / "app" / "push.js").read_text(encoding="utf-8")))
        keys |= set(re.findall(r'data-i18n(?:-title|-aria)?="(push\.[A-Za-z]+)"', html))
        self.assertGreater(len(keys), 20)
        for key in sorted(keys):
            self.assertEqual(i18n.count(f'"{key}":'), 2, f"{key} needs an English and a Chinese string")
        # The service worker stays out of static/*.js, which are page scripts.
        self.assertFalse((STATIC_ROOT / "sw.js").exists())


if __name__ == "__main__":
    unittest.main()
