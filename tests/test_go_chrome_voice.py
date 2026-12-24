"""Exercise the real settings and composer with a controlled microphone and local STT server."""

import http.server
import threading

from tests import go_chrome_harness


class GoChromeVoiceTest(go_chrome_harness.GoChromeTest):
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
        await self.cdp.eval_js("""(() => {
            window.released = 0;
            window.recordType = 'audio/mp4';
            navigator.mediaDevices.getUserMedia = async () => ({
                getTracks: () => [{stop() { released++; }}],
            });
            window.MediaRecorder = class {
                static isTypeSupported(type) { return type.startsWith(window.recordType); }
                constructor(stream, options) { this.mimeType = options.mimeType; }
                start() { this.state = 'recording'; }
                stop() {
                    this.state = 'inactive';
                    queueMicrotask(() => {
                        this.ondataavailable({data: new Blob(['fixture'], {type: this.mimeType})});
                        this.onstop();
                    });
                }
            };
        })()""")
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
        await self.click("#voice-cancel", touch=True)
        await self.wait("released === 1 && !q('#voice-bar').checkVisibility()")
        self.assertEqual(uploads, [])
        self.assertEqual(await self.composer_value(), "start end")
        await self.cdp.eval_js("""(() => {
            const input = document.querySelector('#composer-input');
            input.focus();
            getSelection().collapse(input.firstChild, 5);
        })()""")
        await self.click("#btn-voice", touch=True)
        await self.wait("q('#voice-status').textContent === '00:01'")
        await self.click("#voice-stop", touch=True)
        await self.wait("released === 2 && val('#composer-input') === 'start voice end'")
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
