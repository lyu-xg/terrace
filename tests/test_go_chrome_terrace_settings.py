"""Exercise the instance settings entry, tab navigation and preferences."""

from tests import go_chrome_harness


class GoChromeTerraceSettingsTest(go_chrome_harness.GoChromeTest):
    @go_chrome_harness.with_sso
    async def test_global_instructions(self):
        await self.open()
        await self.open_terrace_settings()
        panel = "#global-instructions-panel summary"
        text = "#global-instructions-text"
        submit = "#global-instructions-form [type=submit]"
        path = "/api/settings/global-instructions"
        await self.click(panel)
        await self.wait("!q('#global-instructions-form fieldset').disabled")
        await self.fill(text, "  简明回答。  ")
        await self.click(submit)
        await self.wait("q('#global-instructions-status').textContent === 'Global instructions saved.'")
        self.assertEqual(self.api(path), {"instructions": "简明回答。"})
        await self.click("#settings-close")
        await self.open_terrace_settings()
        await self.click(panel)
        await self.wait("q('#global-instructions-text').value === '简明回答。' && !q('#global-instructions-status').textContent")
        await self.fill(text, "")
        await self.click(submit)
        await self.wait("q('#global-instructions-status').textContent === 'Global instructions saved.'")
        self.assertEqual(self.api(path), {"instructions": ""})

    @go_chrome_harness.with_sso
    async def test_guardrails_settings_and_tasks(self):
        thread = self.new_project("Example")["coordinator"]["id"]
        await self.open(thread=thread)
        await self.open_terrace_settings()
        await self.click("#guard-panel summary")
        await self.wait("!q('#guard-form fieldset').disabled")
        await self.click("#guard-form [name=enabled]")
        await self.cdp.eval_js("document.querySelector('#guard-form [name=consecutive_tool_errors]').value = 1")
        await self.click("#guard-form [type=submit]")
        await self.wait("!q('#guard-form fieldset').disabled")
        self.assertTrue(self.api("/api/settings/guardrails")["policy"]["enabled"])
        await self.click("#settings-close")
        (self.root / "tool-events.json").write_text(
            '[{"step_type":"tool","step_index":1,"state":"DONE","tool_info":{"error":"fixture error"}}]'
        )
        self.api(f"/api/threads/{thread}/messages", "POST", {"content": "Run a tool"})
        await self.wait("document.querySelector('.runtime-notice:not(.hidden)')?.textContent.includes('Consecutive tool failures')")
        await self.click("#btn-sidebar-tasks")
        await self.visible("[data-guard-resume]")
        self.assertEqual(await self.cdp.eval_js(
            "document.querySelectorAll('#tasks-needs-you-list [role=listitem]').length"), 1)
        await self.click("[data-guard-resume]")
        await self.wait("!q('[data-guard-resume]')")

    async def test_font_size_switch_and_reload(self):
        thread = self.new_project("Reading")["coordinator"]["id"]
        self.seed_unread_transcript(thread, [
            ("question", "user", "How do I print a greeting?", []),
            ("reply", "assistant", "Try this.\n\n```python\nprint('Hello')\n```", []),
        ])
        await self.open(thread=thread)
        await self.wait("q('html').dataset.fontSize === 'standard' && !localStorage.getItem('terrace_font_size')")
        for size, key, code, fonts in [
            ("compact", "Home", 36, [14, 14.5, 14.25, 12.5, 14.5]),
            ("large", "End", 35, [16, 16.5, 16.25, 14.5, 16.5]),
            ("standard", "ArrowUp", 38, [15, 15.5, 15.25, 13.5, 15.5]),
        ]:
            await self.open_terrace_settings()
            await self.focus("#settings-font-size")
            await self.press(key, code)
            check = f"""q('html').dataset.fontSize === '{size}' && q('#settings-font-size').value === '{size}'
                && localStorage.getItem('terrace_font_size') === '{size}' && q('#conn-dot.ok') && q('.md-body pre code')"""
            await self.wait(check)
            self.assertEqual(await self.cdp.eval_js("""['body', '.role-assistant .msg-bubble',
                '.role-user .msg-bubble', '.md-body pre code', '#composer-input'].map(selector =>
                    parseFloat(getComputedStyle(document.querySelector(selector)).fontSize))"""), fonts)
            await self.cdp.reload()
            await self.wait(check)

    async def test_conversation_width(self):
        thread = self.new_project("Reading")["coordinator"]["id"]
        self.seed_unread_transcript(thread, [
            ("question", "user", "A long question. " * 30, []),
            ("reply", "assistant", "A detailed answer. " * 30, []),
        ])
        await self.open(1680, 960, thread=thread)
        await self.wait("q('.msg-wrap.role-user') && q('html').dataset.contentWidth === 'standard'")
        await self.open_terrace_settings()

        async def choose(setting, value):
            await self.cdp.eval_js(f"""(() => {{
                const select = document.querySelector('#settings-{setting}');
                select.value = '{value}';
                select.dispatchEvent(new Event('change', {{ bubbles: true }}));
            }})()""")

        fits = """[document.documentElement, ...document.querySelectorAll(
            '.messages-container, .msg-wrap, .composer-wrap, .composer-box'
        )].every(el => el.scrollWidth <= el.clientWidth)"""
        for width, limits in [
            ("standard", [880, 940, 820]),
            ("wide", [1120, 1180, 1060]),
            ("full", [None, None, None]),
        ]:
            if width != "standard":
                await choose("content-width", width)
            for size, limit in zip(("standard", "large", "compact"), limits):
                if size != "standard" or width != "standard":
                    await choose("font-size", size)
                await self.wait(fits)
                widths = await self.cdp.eval_js("""['.msg-wrap', '.composer-box'].map(selector => {
                    const el = document.querySelector(selector);
                    const parent = el.parentElement;
                    const style = getComputedStyle(parent);
                    return [el.offsetWidth, parent.clientWidth - parseFloat(style.paddingLeft)
                        - parseFloat(style.paddingRight)];
                })""")
                for actual, available in widths:
                    self.assertEqual(actual, limit or available, (width, size))
        await self.cdp.reload()
        await self.wait("""q('#conn-dot.ok') && q('.msg-wrap.role-user') &&
            q('html').dataset.contentWidth === 'full' && q('#settings-content-width').value === 'full'""")
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.wait(f"innerWidth === 390 && {fits}")
        await self.cdp.set_viewport(1680, 960)
        await self.click("#btn-mode-chat")
        await self.wait("location.hash.startsWith('#chat/chat_') && q('#composer-wrap').checkVisibility()")
        await self.wait("q('#composer-box').offsetWidth === q('#composer-wrap').clientWidth - 40")
        await self.cdp.set_viewport(390, 844, mobile=True)
        await self.wait(f"innerWidth === 390 && {fits}")

    async def test_settings_desktop(self):
        await self.check_settings(1440, 900, mobile=False)

    async def test_settings_mobile(self):
        await self.check_settings(320, 640, mobile=True)

    async def check_settings(self, width, height, *, mobile):
        project = self.new_project("Studio")
        await self.open(width, height, mobile=mobile, thread=project["coordinator"]["id"])
        if mobile:
            await self.open_phone_sidebar()
        self.assertEqual(await self.cdp.eval_js(
            "Array.from(document.querySelector('.sidebar-footer').children, el => el.id)"
        ), ["conn-dot", "user-label", "btn-terrace-settings"])
        await self.wait("q('#conn-dot.ok')")
        self.assertTrue(await self.cdp.eval_js("""(() => {
            const dot = document.querySelector('#conn-dot.ok');
            if (dot.checkVisibility()) return false;
            dot.classList.replace('ok', 'err');
            const visible = dot.checkVisibility();
            dot.classList.replace('err', 'ok');
            return visible;
        })()"""))
        await self.wait("""q('#user-label').checkVisibility() && q('#user-label').getBoundingClientRect().width >= 20
            && q('#user-label').scrollWidth <= q('#user-label').clientWidth""")
        await self.choose_theme("light", touch=mobile)
        await self.cdp.eval_js("""(() => {
            const original = window.fetch;
            window.usageLoads = 0;
            window.fetch = (url, ...args) => {
                if (String(url).includes('/api/usage?')) window.usageLoads++;
                return original(url, ...args);
            };
        })()""")
        await self.open_terrace_settings(touch=mobile)
        await self.wait("""!q('#sidebar.open') && q('#modal-terrace-settings').matches(':modal')
            && q('[data-setting-theme=light]').ariaPressed === 'true'
            && !q('#settings-tab-notifications').checkVisibility()
            && !q('#settings-tab-federation').checkVisibility()""")
        orientation = "horizontal" if mobile else "vertical"
        await self.wait(f"q('.settings-tabs').ariaOrientation === '{orientation}'")
        await self.click("#btn-lang", touch=mobile)
        await self.wait("""q('#btn-lang').dataset.activeLang === 'zh' && q('#settings-title').textContent === 'Terrace 设置'
            && q('#settings-font-size').selectedOptions[0].textContent === '标准'
            && [...q("#settings-content-width").options].map(o => o.textContent).join() === "标准,宽屏,铺满"
            && q('#settings-tab-bridges').textContent.trim() === '远程节点'""")
        await self.click("[data-setting-theme=dark]", touch=mobile)
        await self.wait("""document.documentElement.dataset.themePref === 'dark' && q('[data-setting-theme=dark]').ariaPressed === 'true'
            && q('[data-setting-theme=dark]').textContent.trim() === '深色'
            && q('[data-setting-theme=system]').ariaPressed === 'false'""")
        self.assertEqual(await self.cdp.eval_js("document.querySelectorAll('#btn-theme, #theme-picker-menu').length"), 0)
        await self.click("[data-setting-theme=system]", touch=mobile)
        await self.click("#btn-lang", touch=mobile)
        await self.wait("""q('#btn-lang').dataset.activeLang === 'en' && q('[data-setting-theme=system]').ariaPressed === 'true'
            && q('[data-setting-theme=system]').textContent.trim() === 'Follow system'""")
        self.assertEqual(await self.cdp.eval_js("window.usageLoads"), 0)
        await self.focus("#settings-tab-general")
        await self.press("ArrowRight" if mobile else "ArrowDown", 39 if mobile else 40)
        await self.wait("window.usageLoads && document.activeElement === q('#settings-tab-usage')")
        await self.visible("#settings-usage")
        await self.press("End", 35)
        await self.visible("#settings-bridges")
        await self.wait("q('#settings-tab-bridges').ariaSelected === 'true' && !q('#settings-usage').checkVisibility()")
        await self.press("Home", 36)
        await self.visible("#settings-general")
        await self.wait("""document.documentElement.scrollWidth <= innerWidth &&
            ['#modal-terrace-settings', '.settings-layout', '#settings-general'].every(selector =>
                q(selector).scrollWidth <= q(selector).clientWidth)""")
        await self.press("Escape", 27)
        await self.wait("!q('#modal-terrace-settings').open")

    async def test_shortcut_backdrop_and_hidden_tab_fallback(self):
        project = self.new_project("Studio")
        await self.open(thread=project["coordinator"]["id"])
        await self.focus("#composer-input")
        await self.press(",", 188, modifiers=2)
        self.assertFalse(await self.cdp.eval_js("document.querySelector('#modal-terrace-settings').open"))
        for modifier in (2, 4):
            await self.focus("#btn-new-project")
            await self.press(",", 188, modifiers=modifier)
            await self.visible("#settings-general")
            await self.click("#settings-tab-bridges")
            await self.cdp.eval_js("""import('./static/app/terrace-settings.js').then(module => {
                module.openTerraceSettings('federation');
            })""")
            await self.visible("#settings-general")
            for kind in ("mousePressed", "mouseReleased"):
                await self.cdp.send("Input.dispatchMouseEvent", {
                    "type": kind, "x": 4, "y": 4, "button": "left", "clickCount": 1,
                })
            await self.wait("!q('#modal-terrace-settings').open && document.activeElement === q('#btn-new-project')")
