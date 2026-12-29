// From repo root, copy this script into a temporary directory under build/.
// There, run npm install --no-package-lock three@0.184.0 fflate@0.8.2 esbuild@0.25.12
// then node build.mjs ../../static/vendor/three (adjust relative path as needed).
import { build } from "esbuild";
import { readFileSync, writeFileSync } from "node:fs";

const out = process.argv[2];
const loaders = ["GLTF", "OBJ", "STL", "3MF"].map(name =>
  `export { ${name === "3MF" ? "ThreeMF" : name}Loader } from "three/addons/loaders/${name}Loader.js";`);
await build({
  stdin: { resolveDir: process.cwd(), contents: `
    export { Box3, Color, DirectionalLight, DoubleSide, GridHelper,
      HemisphereLight, LoadingManager, Mesh,
      MeshStandardMaterial, PerspectiveCamera, Plane, Raycaster, Scene,
      Vector2, Vector3, WebGLRenderer } from "three";
    export { OrbitControls } from "three/addons/controls/OrbitControls.js";
    ${loaders.join("\n")}
  ` },
  // Use the pinned MIT package for 3MF. Bound archive expansion before allocation.
  plugins: [{
    name: "bounded-3mf",
    setup(builder) {
      builder.onResolve({ filter: /\/fflate\.module\.js$/ }, () => ({ path: "zip", namespace: "3mf" }));
      builder.onLoad({ filter: /.*/, namespace: "3mf" }, () => ({
        resolveDir: process.cwd(), contents: `
          import { unzipSync as unzip } from "fflate";
          export function unzipSync(data) {
            let remaining = 128 * 1024 * 1024;
            return unzip(data, { filter(entry) {
              remaining -= Math.max(entry.size, entry.originalSize);
              if (remaining < 0) throw new Error("3MF exceeds archive limit");
              return true;
            }});
          }`,
      }));
    },
  }],
  bundle: true, minify: true, format: "esm", legalComments: "none",
  // Escape multiline shader literals, including their significant whitespace.
  supported: { "template-literal": false },
  outfile: out + "/three-viewer.min.js",
});
writeFileSync(out + "/LICENSE", ["three", "fflate"].map(pkg =>
  pkg + "\n\n" + readFileSync("node_modules/" + pkg + "/LICENSE", "utf8").trimEnd() + "\n").join("\n"));
