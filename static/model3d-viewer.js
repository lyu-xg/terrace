// The engine and loaders are fetched only when a file preview mounts this module.
import * as T from "./vendor/three/three-viewer.min.js";

const maxBytes = 50 * 1024 * 1024;
const number = value => String(Number(value.toPrecision(7)));
const vector = v => v.toArray().map(number);

async function loadModel(url, format, signal) {
  const response = await fetch(url, { credentials: "same-origin", mode: "same-origin", signal });
  if (!response.ok || Number(response.headers.get("Content-Length")) > maxBytes) throw new Error();
  const data = await response.arrayBuffer();
  if (!data.byteLength || data.byteLength > maxBytes) throw new Error();

  // Never resolve paths, network URLs or sibling files from an untrusted model.
  const manager = new T.LoadingManager();
  manager.setURLModifier(resource => {
    if (/^(blob:|data:)/i.test(resource)) return resource;
    throw new Error("External model resource");
  });
  switch (format) {
    case "glb": {
      const gltf = await new T.GLTFLoader(manager).parseAsync(data, "");
      return gltf.scene;
    }
    case "3mf": return new T.ThreeMFLoader(manager).parse(data);
    case "obj": return new T.OBJLoader(manager).parse(new TextDecoder("utf-8", { fatal: true }).decode(data));
    case "stl": {
      // Recheck before the loader allocates from an untrusted triangle count.
      const binary = data.byteLength >= 84 &&
        84 + 50 * new DataView(data).getUint32(80, true) === data.byteLength;
      const source = binary ? data : new TextDecoder("utf-8", { fatal: true }).decode(data).trimStart();
      if (!binary && !source.startsWith("solid")) throw new Error();
      const geometry = new T.STLLoader(manager).parse(source);
      return new T.Mesh(geometry, new T.MeshStandardMaterial({
        color: geometry.hasColors ? 0xffffff : 0x97afc5, vertexColors: !!geometry.hasColors,
      }));
    }
    default: throw new Error();
  }
}

function release(root) {
  const resources = new Set();
  root.traverse(node => {
    if (node.geometry) resources.add(node.geometry);
    if (node.skeleton) resources.add(node.skeleton);
    if (node.isInstancedMesh) resources.add(node);
    for (const material of [].concat(node.material || [])) {
      resources.add(material);
      for (const value of Object.values(material)) {
        if (value?.isTexture) resources.add(value);
      }
    }
  });
  for (const resource of resources) {
    if (resource.isTexture) resource.image?.close?.();
    resource.dispose();
  }
}

export function mountModel3DViewer(container, { url, filename, theme, t }) {
  const format = filename.split(".").pop().toLowerCase();
  const zUp = format === "3mf" || format === "stl";
  const tr = key => t("model3d." + key);
  const controller = new AbortController();
  const { signal } = controller;
  const scene = new T.Scene();
  const camera = new T.PerspectiveCamera(36);
  if (zUp) camera.up.set(0, 0, 1);
  const root = document.createElement("div");
  root.className = "model3d";
  container.replaceChildren(root);
  const add = (parent, tag, className, text = "") => {
    const node = document.createElement(tag);
    node.className = className;
    node.textContent = text;
    parent.append(node);
    return node;
  };
  const status = add(root, "div", "preview-state-box", t("preview.loading"));
  status.setAttribute("role", "status");
  const canvas = document.createElement("canvas");
  canvas.setAttribute("aria-label", filename);
  const parts = [];
  const materials = new Set();
  const points = [];
  let renderer, controls, observer, viewport, grid, overlay, readout, clearButton;
  let box, center, size, radius, plane, measuring = false;
  let frame = 0;

  function dispose() {
    if (signal.aborted) return;
    controller.abort();
    cancelAnimationFrame(frame);
    observer?.disconnect();
    controls?.dispose();
    release(scene);
    renderer?.dispose();
    renderer?.forceContextLoss();
    root.remove();
  }

  function fail(key) {
    if (signal.aborted) return;
    dispose();
    add(container, "div", "preview-state-box", tr(key));
  }

  function render() {
    if (frame || signal.aborted || !viewport) return;
    frame = requestAnimationFrame(() => {
      frame = 0;
      renderer.render(scene, camera);
      drawMeasurement();
    });
  }

  function setTheme(next) {
    theme = next;
    const dark = theme === "dark";
    scene.background = new T.Color(dark ? 0x202329 : 0xf1f3f6);
    if (grid) grid.material.opacity = dark ? 0.32 : 0.24;
    render();
  }

  function fit(view) {
    const direction = camera.position.clone().sub(controls.target);
    if (view === "iso") direction.set(...(zUp ? [1, -1.6, 1] : [1, 1, 1.6]));
    if (view === "front") direction.set(...(zUp ? [0, -1, 0] : [0, 0, 1]));
    if (view === "right") direction.set(1, 0, 0);
    if (view === "top") direction.copy(camera.up);
    const halfAngle = Math.atan(Math.tan(camera.fov * Math.PI / 360) * Math.min(1, camera.aspect));
    const distance = 1.1 * radius / Math.sin(halfAngle);
    controls.target.copy(center);
    camera.position.copy(center).addScaledVector(direction.normalize(), distance);
    controls.update();
    render();
  }

  function resize() {
    if (!viewport || signal.aborted) return;
    const { clientWidth: width, clientHeight: height } = viewport;
    if (!width || !height) return;
    camera.aspect = width / height;
    camera.updateProjectionMatrix();
    renderer.setPixelRatio(Math.min(window.devicePixelRatio || 1, 2));
    renderer.setSize(width, height, false);
    render();
  }

  // Project surface hits on every camera change. SVG keeps markers legible
  // at every zoom level without depth fighting against the selected surface.
  function drawMeasurement() {
    overlay.replaceChildren();
    const projected = points.map(p => p.clone().project(camera));
    if (projected.some(p => Math.abs(p.z) > 1)) return;
    const shape = (tag, attrs) => {
      const node = document.createElementNS("http://www.w3.org/2000/svg", tag);
      for (const [name, value] of Object.entries(attrs)) node.setAttribute(name, value);
      overlay.append(node);
    };
    const xy = projected.map(p => [(1 + p.x) * viewport.clientWidth / 2, (1 - p.y) * viewport.clientHeight / 2]);
    if (xy.length === 2) {
      const [[x1, y1], [x2, y2]] = xy;
      shape("line", { x1, y1, x2, y2 });
    }
    for (const [cx, cy] of xy) shape("circle", { cx, cy, r: 5 });
  }

  function measure(point) {
    if (!point || points.length === 2) points.length = 0;
    if (point) points.push(point);
    readout.hidden = !measuring;
    clearButton.hidden = !points.length;
    readout.textContent = tr(points.length ? "second" : "first");
    if (points.length === 2) {
      const delta = points[1].clone().sub(points[0]);
      const [x, y, z] = vector(delta);
      readout.textContent = tr("distance") + " " + number(delta.length()) + "   ΔX " + x + "   ΔY " + y + "   ΔZ " + z;
    }
    render();
  }

  function bindPicking() {
    let start;
    canvas.addEventListener("pointerdown", e => {
      start = measuring && e.isPrimary && e.button === 0 ? e : null;
    }, { signal });
    canvas.addEventListener("pointerup", e => {
      if (!start || e.pointerId !== start.pointerId ||
          Math.hypot(e.clientX - start.clientX, e.clientY - start.clientY) > 4) return;
      start = null;
      const rect = canvas.getBoundingClientRect();
      const pointer = new T.Vector2(
        (e.clientX - rect.left) / rect.width * 2 - 1,
        1 - (e.clientY - rect.top) / rect.height * 2,
      );
      const ray = new T.Raycaster();
      ray.setFromCamera(pointer, camera);
      const hit = ray.intersectObjects(parts, false).find(({ point, object }) => {
        if (plane && plane.distanceToPoint(point) < 0) return false;
        for (let node = object; node; node = node.parent) if (!node.visible) return false;
        return true;
      });
      if (hit) measure(hit.point);
    }, { signal });
  }

  function buildUI() {
    status.remove();
    const toolbar = add(root, "div", "model3d-toolbar");
    const views = add(toolbar, "div", "model3d-group");
    const tools = add(toolbar, "div", "model3d-group");
    const section = add(root, "div", "model3d-section");
    section.hidden = true;
    viewport = add(root, "div", "model3d-viewport");
    viewport.append(canvas);
    overlay = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    viewport.append(overlay);
    const panel = add(viewport, "div", "model3d-parts");
    panel.hidden = true;
    readout = add(viewport, "output", "model3d-measure");
    readout.hidden = true;
    const button = (parent, name, action) => {
      const btn = add(parent, "button", "model3d-btn", tr(name));
      btn.type = "button";
      btn.dataset.tool = name;
      btn.addEventListener("click", action, { signal });
      return btn;
    };
    const toggle = (name, action) => {
      const btn = button(tools, name, () => {
        const on = btn.getAttribute("aria-pressed") !== "true";
        btn.setAttribute("aria-pressed", String(on));
        action(on);
        render();
      });
      btn.setAttribute("aria-pressed", "false");
    };
    for (const view of ["iso", "front", "right", "top", "fit"]) button(views, view, () => fit(view));
    toggle("grid", on => { grid.visible = on; });
    toggle("wire", on => {
      for (const material of materials) material.wireframe = on;
    });

    const axisButtons = add(section, "div", "model3d-group");
    const slider = add(section, "input", "model3d-slider");
    slider.type = "range";
    slider.setAttribute("aria-label", tr("section"));
    slider.step = "any";
    const value = add(section, "output", "model3d-value");
    let axis = "x";
    const updateSection = () => {
      value.textContent = axis.toUpperCase() + " = " + number(slider.valueAsNumber);
      plane = section.hidden ? null : new T.Plane(new T.Vector3(), slider.valueAsNumber);
      if (plane) plane.normal[axis] = -1;
      for (const material of materials) material.clippingPlanes = plane ? [plane] : null;
      measure();
    };
    const selectAxis = next => {
      axis = next;
      for (const btn of axisButtons.children) btn.setAttribute("aria-pressed", String(btn.dataset.tool === axis));
      slider.min = box.min[axis];
      slider.max = box.max[axis];
      slider.value = center[axis];
      updateSection();
    };
    for (const name of ["x", "y", "z"]) button(axisButtons, name, () => selectAxis(name));
    slider.addEventListener("input", updateSection, { signal });
    toggle("section", on => {
      section.hidden = !on;
      selectAxis(axis);
    });
    toggle("measure", on => {
      measuring = on;
      canvas.classList.toggle("is-measuring", on);
      measure();
    });
    clearButton = button(tools, "clear", () => measure());
    clearButton.hidden = true;
    if (parts.length > 1) {
      toggle("parts", on => { panel.hidden = !on; });
      for (const [i, part] of parts.entries()) {
        const name = part.name || part.parent?.name || tr("part") + " " + (i + 1);
        const row = button(panel, "part", () => {
          part.visible = !part.visible;
          row.setAttribute("aria-pressed", String(part.visible));
          measure();
        });
        row.textContent = name;
        row.title = name;
        row.setAttribute("aria-pressed", String(part.visible));
      }
    }
    const info = add(root, "div", "model3d-info");
    add(info, "strong", "model3d-format", format.toUpperCase());
    const [x, y, z] = vector(size);
    const dimensions = zUp ? [x, y, z] : [x, z, y];
    add(info, "span", "model3d-size", tr("dimensions") + "  " + dimensions.join(" × "));
    const triangles = parts.reduce((sum, part) => {
      const g = part.geometry;
      return sum + Math.floor((g.index || g.attributes.position).count / 3) * (part.isInstancedMesh ? part.count : 1);
    }, 0);
    add(info, "span", "", tr("parts") + " " + parts.length);
    add(info, "span", "", tr("triangles") + " " + triangles.toLocaleString());
    bindPicking();
  }

  async function init() {
    const context = canvas.getContext("webgl2", { antialias: true });
    if (!context) return fail("webgl");
    renderer = new T.WebGLRenderer({ canvas, context, antialias: true });
    renderer.localClippingEnabled = true;
    canvas.addEventListener("webglcontextlost", () => fail("webgl"), { signal });
    const model = await loadModel(url, format, signal);
    if (signal.aborted) return release(model);
    scene.add(model);
    model.traverse(node => {
      if (node.isLight) node.visible = false;
      if (!node.isMesh) return;
      parts.push(node);
      for (const mat of [].concat(node.material)) {
        mat.side = T.DoubleSide;
        materials.add(mat);
      }
      if (!node.geometry.attributes.normal) node.geometry.computeVertexNormals();
    });
    box = new T.Box3().setFromObject(model, true);
    center = box.getCenter(new T.Vector3());
    size = box.getSize(new T.Vector3());
    radius = size.length() / 2;
    if (!parts.length || !radius || !Number.isFinite(radius)) throw new Error();
    camera.near = radius / 1000;
    camera.far = radius * 200;
    controls = new T.OrbitControls(camera, canvas);
    controls.minDistance = radius / 100;
    controls.maxDistance = radius * 100;
    controls.addEventListener("change", render);
    grid = new T.GridHelper(radius * 4, 40, 0x758499, 0x87919e);
    grid.material.transparent = true;
    grid.material.depthWrite = false;
    grid.visible = false;
    grid.position.copy(center).addScaledVector(camera.up, -(zUp ? size.z : size.y) / 2 - radius * 0.001);
    if (zUp) grid.rotation.x = Math.PI / 2;
    scene.add(grid);
    const sky = new T.HemisphereLight(0xffffff, 0xb3bccc, 1.55);
    sky.position.copy(camera.up);
    scene.add(sky);
    for (const [x, y, z, intensity] of [[4, 7, 3, 2.1], [-4, 2, 4, 0.85], [1, 4, -5, 1.6]]) {
      const light = new T.DirectionalLight(0xffffff, intensity);
      light.position.set(...(zUp ? [x, -z, y] : [x, y, z]));
      scene.add(light);
    }
    buildUI();
    setTheme(theme);
    resize();
    fit("iso");
    observer = new ResizeObserver(resize);
    observer.observe(viewport);
  }

  init().catch(() => fail("error"));
  return { setTheme, resize, dispose };
}
