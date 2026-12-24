"""Exercise the real settings and composer with a controlled microphone and local STT server."""

import http.server
import threading

from tests import go_chrome_harness


class GoChromeVoiceTest(go_chrome_harness.GoChromeTest):
    async def mock_recorder(self):
        await self.cdp.eval_js("""(() => {
            window.released = 0;
            window.releasedBeforeStop = false;
            window.recordType = 'audio/mp4';
            navigator.mediaDevices.getUserMedia = async () => {
                const track = {stop() { this.ended = true; released++; }};
                return {getTracks: () => [track]};
            };
            window.MediaRecorder = class {
                static isTypeSupported(type) { return type.startsWith(window.recordType); }
                constructor(stream, options) {
                    this.track = stream.getTracks()[0];
                    this.mimeType = window.containerType ?? '';
                    window.negotiated = options.mimeType;
                }
                start() { this.state = 'recording'; }
                stop() {
                    this.state = 'inactive';
                    setTimeout(() => {
                        this.ondataavailable({data: new Blob(['fixture'])});
                        if (this.track.ended) window.releasedBeforeStop = true;
                        this.onstop();
                    }, 0);
                }
            };
        })()""")

    def enable_voice(self):
        self.api("/api/settings/stt", "PUT", {
            "enabled": True, "base_url": "http://localhost:8080/v1", "api_key_env": "",
        })

    @go_chrome_harness.with_sso
    async def test_voice_input(self):
        uploads = []

        class Transcriber(http.server.BaseHTTPRequestHandler):
            def do_POST(self):
                uploads.append((self.path, self.rfile.read(int(self.headers["Content-Length"]))))
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(b'{"text":"voice"}')

            def log_message(self, *args):
                pass

        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Transcriber)
        self.addCleanup(server.server_close)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.shutdown)
        thread = self.new_project("Voice")["coordinator"]["id"]
        await self.open(375, 812, mobile=True, thread=thread)
        await self.wait("!q('#btn-voice').checkVisibility()")
        await self.mock_recorder()
        await self.open_phone_sidebar()
        await self.open_terrace_settings(touch=True)
        await self.click("#voice-settings summary", touch=True)
        await self.wait("!q('#stt-fields').disabled && q('#stt-model').value === 'gpt-4o-mini-transcribe'")
        await self.click("#stt-enabled", touch=True)
        await self.fill("#stt-base_url", f"http://127.0.0.1:{server.server_port}/v1")
        await self.fill("#stt-api_key_env", "")
        await self.click("#stt-fields button[type=submit]", touch=True)
        await self.wait("q('#stt-status').dataset.i18n === 'voice.saved' && !q('#stt-key').value")
        await self.click("#settings-close", touch=True)
        await self.visible("#btn-voice")
        await self.fill("#composer-input", "start end")
        await self.click("#btn-voice", touch=True)
        await self.wait("document.activeElement === q('#voice-cancel')")
        await self.click("#voice-cancel", touch=True)
        await self.wait("released === 1 && !q('#voice-bar').checkVisibility() && document.activeElement === q('#btn-voice')")
        self.assertEqual(uploads, [])
        self.assertEqual(await self.composer_value(), "start end")
        await self.cdp.eval_js("""(() => {
            const input = document.querySelector('#composer-input');
            input.focus();
            getSelection().collapse(input.firstChild, 5);
        })()""")
        await self.click("#btn-voice", touch=True)
        await self.wait("q('#voice-timer').textContent === '00:01'")
        await self.wait("""q('#voice-status').textContent === 'Recording started' &&
            !q('#voice-timer').closest('[role=status]') && negotiated === 'audio/mp4'""")
        await self.click("#voice-stop", touch=True)
        await self.wait("released === 2 && val('#composer-input') === 'start voice end'")
        self.assertFalse(await self.cdp.eval_js("releasedBeforeStop"))
        await self.wait("document.activeElement === q('#composer-input')")
        self.assertEqual(uploads[0][0], "/v1/audio/transcriptions")
        self.assertIn(b'filename="recording.m4a"', uploads[0][1])
        await self.open(thread=thread)
        await self.wait("val('#composer-input') === 'start voice end'")
        await self.visible("#btn-voice")
        await self.cdp.eval_js("""(() => {
            navigator.mediaDevices.getUserMedia = () => new Promise(resolve => window.grant = resolve);
        })()""")
        await self.click("#btn-voice")
        await self.click("#voice-cancel")
        await self.cdp.eval_js("window.grant({getTracks: () => [{stop() { window.released = true; }}]})")
        await self.wait("window.released && !q('#voice-bar').checkVisibility()")
        self.assertEqual(len(uploads), 1)

    @go_chrome_harness.with_sso
    async def test_split_focus_abort_and_hidden_composer(self):
        self.enable_voice()
        project = self.new_project("Voice panes")
        pid = project["project"]["id"]
        worker = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "First worker", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        other = self.api(f"/api/projects/{pid}/threads", "POST", {
            "title": "Second worker", "workspace_mode": "shared", "auto_start": False,
        })["thread"]["id"]
        await self.open(thread=worker)
        await self.visible("#worker-btn-voice")
        await self.mock_recorder()
        await self.cdp.eval_js("""(() => {
            const original = window.fetch;
            window.uploads = [];
            window.fetch = (url, opts) => {
                if (!String(url).endsWith('/api/transcribe')) return original(url, opts);
                const {signal, body} = opts;
                return new Promise(resolve => uploads.push({
                    signal, filename: body.get("audio").name,
                    finish: () => resolve(Response.json({text: "spoken"})),
                }));
            };
        })()""")

        async def stop_worker(count):
            await self.visible("#worker-voice-stop")
            await self.wait("q('#worker-voice-timer').textContent !== '00:00'")
            await self.click("#worker-voice-stop")
            await self.wait(f"uploads.length === {count} && released === {count}")

        await self.fill("#composer-input", "keep")
        await self.cdp.eval_js("window.containerType = ' Video/WebM ; codecs=opus'")
        await self.click("#worker-btn-voice")
        await self.visible("#worker-voice-stop")
        await self.click("#composer-input")
        await self.wait("released === 0 && q('#worker-voice-stop').checkVisibility()")
        await stop_worker(1)
        await self.click("#composer-input")
        await self.wait("!uploads[0].signal.aborted && uploads[0].filename === 'recording.webm'")
        await self.cdp.eval_js("uploads[0].finish()")
        await self.wait("""val('#worker-composer-input') === 'spoken' && val('#composer-input') === 'keep'
            && document.activeElement === q('#composer-input')""")

        # A modal may be open when an otherwise valid transcript arrives.
        await self.cdp.eval_js("window.containerType = 'video/mp4'")
        await self.click("#worker-btn-voice")
        await stop_worker(2)
        await self.wait("uploads[1].filename === 'recording.m4a'")
        await self.open_terrace_settings()
        await self.cdp.eval_js("uploads[1].finish()")
        await self.wait("""val('#worker-composer-input') === 'spoken spoken' &&
            q('#modal-terrace-settings').contains(document.activeElement)""")
        await self.click("#settings-close")

        await self.click("#worker-btn-voice")
        await stop_worker(3)
        await self.cdp.eval_js("""(() => {
            document.querySelector('#worker-composer-wrap').classList.add('hidden');
            uploads[2].finish();
        })()""")
        await self.wait("q('#worker-voice-bar').classList.contains('hidden')")
        self.assertEqual(await self.composer_value("#worker-composer-input"), "spoken spoken")
        await self.cdp.eval_js("document.querySelector('#worker-composer-wrap').classList.remove('hidden')")

        await self.click("#worker-btn-voice")
        await stop_worker(4)
        await self.click(f'#worker-list [data-thread-id="{other}"]')
        await self.wait(f"uploads[3].signal.aborted && location.hash === '#thread/{other}'")
        await self.fill("#worker-composer-input", "new draft")
        # Even a late response from a transport ignoring abort must be harmless.
        await self.cdp.eval_js("uploads[3].finish()")
        self.assertEqual(await self.composer_value("#worker-composer-input"), "new draft")
        await self.click("#worker-btn-voice")
        await stop_worker(5)
        await self.click("#btn-close-worker-pane")
        await self.wait("uploads[4].signal.aborted && !q('#worker-pane').checkVisibility()")
        await self.cdp.eval_js("uploads[4].finish()")
        self.assertEqual(await self.composer_value(), "keep")
        self.assertEqual(await self.cdp.eval_js(f"localStorage.getItem('terrace_draft_{worker}')"), "spoken spoken")
        self.assertEqual(await self.cdp.eval_js(f"localStorage.getItem('terrace_draft_{other}')"), "new draft")
        self.assertFalse(await self.cdp.eval_js("releasedBeforeStop"))

    @go_chrome_harness.with_sso
    async def test_voice_settings(self):
        self.enable_voice()
        thread = self.new_project("Voice settings")["coordinator"]["id"]
        await self.open(thread=thread)
        await self.visible("#btn-voice")
        await self.open_terrace_settings()
        await self.cdp.eval_js("""(() => {
            const original = window.fetch;
            window.fetch = (url, opts) => {
                if (!window.finishStale && String(url).endsWith('/api/settings/stt')) {
                    return new Promise(resolve => window.finishStale = () =>
                        resolve(Response.json({model: 'stale'})));
                }
                return original(url, opts);
            };
        })()""")
        await self.click("#voice-settings summary")
        await self.wait("!!window.finishStale")
        await self.click("#voice-settings summary")
        await self.click("#voice-settings summary")
        await self.wait("!q('#stt-fields').disabled && q('#stt-enabled').checked")
        await self.fill("#stt-key", "fixture-value")
        await self.cdp.eval_js("window.finishStale()")
        await self.wait("q('#stt-key').value && q('#stt-model').value !== 'stale'")
        await self.click("#stt-fields button[type=submit]")
        await self.wait("!q('#stt-key').value && !q('#stt-clear').disabled")
        await self.click("#stt-clear")
        await self.fill("#stt-key", "   ")
        await self.wait("q('#stt-key-source').dataset.i18n === 'voice.clearing'")
        await self.click("#stt-enabled")
        await self.click("#stt-fields button[type=submit]")
        await self.wait("""q('#stt-status').dataset.i18n === 'voice.saved' &&
            q('#stt-key-source').dataset.i18n === 'voice.noKey' && q('#btn-voice').classList.contains('hidden')""")
        self.assertFalse(self.api("/api/settings/stt")["api_key_configured"])

    @go_chrome_harness.with_sso
    async def test_voice_missing_media_devices(self):
        self.enable_voice()
        thread = self.new_project("No microphone")["coordinator"]["id"]
        await self.cdp.send("Page.addScriptToEvaluateOnNewDocument", {
            "source": "Object.defineProperty(navigator, 'mediaDevices', {value: undefined})",
        })
        await self.open(thread=thread)
        await self.wait("!navigator.mediaDevices && !q('#btn-voice').checkVisibility()")
