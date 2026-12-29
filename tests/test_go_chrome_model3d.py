"""Workspace model preview against the embedded frontend and software WebGL."""

import json
import struct
import zipfile

from tests.go_chrome_harness import GoChromeTest, with_sso


def two_parts(*, external=False):
    # Two named instances of one triangle. All dimensions are in model units.
    vertices = struct.pack("<9f", -1, -1, 0, 1, -1, 0, 0, 1, 0)
    doc = {
        "asset": {"version": "2.0"}, "scene": 0, "scenes": [{"nodes": [0, 1]}],
        "nodes": [{"name": "Plate", "mesh": 0}, {"name": "Shim", "mesh": 0, "translation": [0, 0, -1]}],
        "meshes": [{"primitives": [{"attributes": {"POSITION": 0}}]}],
        "accessors": [{"bufferView": 0, "componentType": 5126, "count": 3, "type": "VEC3",
                       "min": [-1, -1, 0], "max": [1, 1, 0]}],
        "bufferViews": [{"buffer": 0, "byteLength": len(vertices)}],
        "buffers": [{"byteLength": len(vertices)}],
    }
    if external:
        doc["buffers"][0]["uri"] = "https://model.example/untrusted.bin"
    metadata = json.dumps(doc).encode()
    metadata += b" " * (-len(metadata) % 4)
    return (struct.pack("<4sIII4s", b"glTF", 2, 28 + len(metadata) + len(vertices), len(metadata), b"JSON")
            + metadata + struct.pack("<I4s", len(vertices), b"BIN\0") + vertices)


class GoChromeModelTest(GoChromeTest):
    graphics_args = ["--disable-gpu", "--enable-unsafe-swiftshader"]

    async def select_file(self, name):
        await self.press("p", 80, modifiers=2)
        await self.visible("#modal-open-file")
        await self.click(f'.open-file-entry[data-file$="/{name}"]')
        await self.visible("#fp-download")

    async def close_model(self):
        await self.cdp.eval_js("window.lastGL = document.querySelector('.model3d canvas').getContext('webgl2'); true")
        await self.click("#modal-file-preview .modal-close")
        await self.wait("!q('.model3d') && window.lastGL.isContextLost()")

    @with_sso
    async def test_model_preview(self):
        project = self.new_project("Models")
        workspace = self.scan / "models"
        (workspace / "sample.stl").write_bytes(
            struct.pack("<80sI12fH", b"fixture", 1, 0, 0, 1, 0, 0, 0, 3, 0, 0, 0, 2, 0, 0))
        (workspace / "assembly.glb").write_bytes(two_parts())
        (workspace / "readme.md").write_text("[Open assembly](assembly.glb)")
        (workspace / "bad.glb").write_bytes(b"glTF")
        (workspace / "remote.glb").write_bytes(two_parts(external=True))
        (workspace / "triangle.obj").write_text("v 0 0 0\nv 1 0 0\nv 0 1 0\nf 1 2 3\n")
        with zipfile.ZipFile(workspace / "plate.3mf", "w", zipfile.ZIP_DEFLATED) as archive:
            archive.writestr("_rels/.rels", '<Relationships><Relationship Target="/3D/3dmodel.model" '
                             'Type="http://schemas.microsoft.com/3dmanufacturing/2013/01/3dmodel"/></Relationships>')
            archive.writestr("3D/3dmodel.model", """<model unit="millimeter"><resources>
              <object id="1" type="model"><mesh><vertices>
              <vertex x="0" y="0" z="0"/><vertex x="5" y="0" z="0"/><vertex x="0" y="4" z="0"/>
              </vertices><triangles><triangle v1="0" v2="1" v3="2"/></triangles></mesh></object>
              </resources><build><item objectid="1"/></build></model>""")
        await self.open(thread=project["coordinator"]["id"])
        self.assertFalse(await self.cdp.eval_js(
            "performance.getEntriesByType('resource').some(r => /model3d-viewer|three-viewer/.test(r.name))"))
        for name, dims in [("sample.stl", "3 × 2 × 0"), ("triangle.obj", "1 × 0 × 1"), ("plate.3mf", "5 × 4 × 0")]:
            await self.select_file(name)
            await self.wait(f"q('.model3d-size')?.textContent.includes('{dims}')")
            await self.close_model()

        for name in ["bad.glb", "remote.glb"]:
            await self.select_file(name)
            await self.wait("q('#fp-body').textContent.includes('Unable to preview') && !q('#fp-body canvas')")
            await self.click("#modal-file-preview .modal-close")
        self.assertFalse(any("model.example" in url for _, url in self.cdp.network_requests))
        await self.select_file("readme.md")
        await self.click("#fp-body .local-file-ref")
        await self.wait("q('.model3d-size')?.textContent.includes('2 × 1 × 2') && q('.model3d canvas').clientHeight > 0")
        self.assertIn("Triangles 2", await self.cdp.eval_js("document.querySelector('.model3d-info').textContent"))

        async def tool(name):
            await self.click(f'.model3d [data-tool="{name}"]')

        for name in ["iso", "right", "top", "fit", "grid", "wire", "section", "y", "z", "x"]:
            await tool(name)
        await self.wait("q('.model3d-slider').min === '-1' && q('.model3d-slider').max === '1'")
        await self.cdp.eval_js("""{
          const range = document.querySelector('.model3d-slider');
          range.value = '0.4'; range.dispatchEvent(new Event('input'));
        }""")
        await self.wait("q('.model3d-value').textContent === 'X = 0.4'")
        for name in ["section", "grid", "wire", "parts"]:
            await tool(name)
        await self.wait("q('.model3d-parts button').textContent === 'Plate'")
        await self.click(".model3d-parts button")
        await self.wait("q('.model3d-parts button').getAttribute('aria-pressed') === 'false'")
        await tool("parts")
        # Read two pixels in the same frame as the front-view render, before
        # the default WebGL drawing buffer is discarded by the compositor.
        self.assertTrue(await self.cdp.eval_js("""new Promise(resolve => {
          const c = document.querySelector('.model3d canvas'), gl = c.getContext('webgl2');
          const pixel = (x, y) => {
            const rgba = new Uint8Array(4);
            gl.readPixels(x, y, 1, 1, gl.RGBA, gl.UNSIGNED_BYTE, rgba);
            return rgba.join(',');
          };
          document.querySelector('.model3d [data-tool=front]').click();
          requestAnimationFrame(() => resolve(pixel(1,1) !== pixel(c.width/2,c.height/2)));
        })"""))
        await tool("measure")
        await self.click(".model3d canvas")
        await self.wait("q('.model3d circle')")
        point = await self.cdp.eval_js("""(() => {
          const r = document.querySelector('.model3d canvas').getBoundingClientRect();
          return {x:r.left+r.width/2+12, y:r.top+r.height/2};
        })()""")
        for kind in ("mousePressed", "mouseReleased"):
            await self.cdp.send("Input.dispatchMouseEvent", {"type": kind, "button": "left", "clickCount": 1, **point})
        await self.wait("q('.model3d line') && q('.model3d-measure').textContent.includes('ΔZ 0')")
        await tool("clear")
        await self.wait("!q('.model3d circle')")
        await self.close_model()
