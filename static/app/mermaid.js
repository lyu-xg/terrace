import { triggerSafeDownload } from "./downloads.js";
import { tr } from "./state.js";
import { copyPlainText } from "./message-blocks.js";
import { hashText } from "./timeline.js";

// The renderer needs layout for HTML labels. Measure offscreen with page CSS
// excluded and network access (including images in untrusted labels) denied.
const MERMAID_SCRIPTS = [
  "static/vendor/mermaid/mermaid.min.js?v=13.0.0",
  "static/vendor/mermaid/html-labels.min.js?v=13.0.0",
];

// Firefox does not resolve 'self' (or relative script URLs) inside about:srcdoc against the
// parent page, so the frame names its two vendor scripts by absolute URL. A CSP host-source
// matches origin plus path and takes no query string, hence origin + pathname for script-src.
function mermaidFrameSource(baseURI) {
  const attr = (text) => String(text).replace(/&/g, "&amp;").replace(/"/g, "&quot;").replace(/</g, "&lt;");
  const urls = MERMAID_SCRIPTS.map((path) => new URL(path, baseURI));
  const sources = urls[0].origin === "null" ? "'self'" : urls.map((url) => url.origin + url.pathname).join(" ");
  const policy = `default-src 'none'; script-src ${sources}; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'`;
  return `<!doctype html><meta http-equiv="Content-Security-Policy" content="${attr(policy)}">`
    + urls.map((url) => `<script src="${attr(url.href)}"></script>`).join("")
    + "<body>";
}

let mermaidLoader;
function loadMermaid() {
  if (mermaidLoader) return mermaidLoader;
  const frame = document.createElement("iframe");
  frame.inert = true;
  frame.setAttribute("aria-hidden", "true");
  frame.style.cssText = "position:fixed;left:-10000px;top:0;width:1024px;visibility:hidden;border:none";
  frame.srcdoc = mermaidFrameSource(document.baseURI);
  mermaidLoader = new Promise((resolve, reject) => {
    frame.onload = () => {
      // Some engines fire a load for the initial about:blank before the srcdoc document.
      if (frame.contentWindow?.location?.href === "about:blank") return;
      const engine = frame.contentWindow;
      if (engine?.mermaid && engine?.mermaidHtml?.htmlLabels) resolve(engine);
      else reject(new Error("Mermaid scripts did not load"));
    };
    frame.onerror = reject;
    document.body.append(frame);
  }).then(async (engine) => {
    engine.mermaid.initialize({ startOnLoad: false, securityLevel: "strict" });
    await engine.mermaid.registerPlugins([engine.mermaidHtml.htmlLabels]);
    return engine;
  }).catch((error) => {
    console.warn("Mermaid load failed:", error);
    frame.remove();
    mermaidLoader = null;
    throw error;
  });
  return mermaidLoader;
}

function mermaidConfig(theme) {
  const css = getComputedStyle(document.documentElement);
  const color = (name) => css.getPropertyValue(name).trim();
  const fontFamily = 'system-ui, "PingFang SC", "Microsoft YaHei", "Noto Sans CJK SC", sans-serif';
  return {
    startOnLoad: false,
    securityLevel: "strict",
    suppressErrorRendering: true,
    secure: ["securityLevel", "startOnLoad", "secure", "maxTextSize", "maxEdges", "suppressErrorRendering",
      "theme", "themeVariables", "fontFamily", "html", "flowchart", "linkSchemes"],
    theme: theme === "dark" ? "dark" : "base",
    fontFamily,
    themeVariables: {
      fontFamily, background: color("--bg-card"), primaryColor: color("--bg-subtle"),
      primaryTextColor: color("--text"), primaryBorderColor: color("--text-muted"),
      lineColor: color("--text-secondary"), textColor: color("--text"),
    },
    flowchart: { htmlLabels: true, useMaxWidth: false, curve: "basis" },
  };
}

let mermaidSerial = 0;
async function renderMermaidSVG(engine, theme, source) {
  const doc = engine.document;
  const scratch = doc.createElement("div");
  doc.body.append(scratch);
  const id = `diagram-${++mermaidSerial}`;
  try {
    engine.mermaid.initialize(mermaidConfig(theme));
    const result = await engine.mermaid.render(id, source, scratch);
    // v13 returns placeholders. Mount only the plugin's sanitized labels,
    // never the diagram's click handlers. Keep the exported SVG self-contained.
    scratch.innerHTML = result.svg;
    engine.mermaidHtml.mountHtmlLabels(scratch, { securityLevel: "strict" });
    const svg = scratch.querySelector("svg");
    if (!svg || svg.querySelector(".error-icon, .error-text")) throw new Error("Invalid diagram");
    svg.querySelectorAll("script, style, image, img, iframe, object, embed, animate, set").forEach(el => el.remove());
    for (const el of [svg, ...svg.querySelectorAll("*")]) {
      for (const attr of [...el.attributes]) {
        if (/^on/i.test(attr.name) || ["href", "src", "srcset", "target"].includes(attr.localName)
            || /url\(\s*[^#]/i.test(attr.value)) el.removeAttributeNode(attr);
      }
    }
    const { width, height } = svg.viewBox.baseVal;
    if (!(width > 0 && height > 0)) throw new Error("Empty diagram");
    svg.style.removeProperty("max-width");
    svg.setAttribute("width", width);
    svg.setAttribute("height", height);
    return new XMLSerializer().serializeToString(svg);
  } finally {
    scratch.remove();
    doc.getElementById("d" + id)?.remove();
  }
}

// Serialize changes to Mermaid's global configuration. Share work across
// streaming replacements and check the source too, in case two hashes collide.
const mermaidCache = new Map();
let mermaidQueue = Promise.resolve();
function cachedMermaid(theme, source) {
  const key = theme + ":" + hashText(source);
  let entry = mermaidCache.get(key);
  mermaidCache.delete(key);
  if (entry?.source !== source) {
    const pending = Promise.all([loadMermaid(), mermaidQueue])
      .then(([engine]) => renderMermaidSVG(engine, theme, source));
    mermaidQueue = pending.catch(() => {});
    entry = { source, pending };
    pending.catch(() => {
      if (mermaidCache.get(key) === entry) mermaidCache.delete(key);
    });
  }
  mermaidCache.set(key, entry);
  if (mermaidCache.size > 64) mermaidCache.delete(mermaidCache.keys().next().value);
  return entry.pending;
}

// Copies can be visible simultaneously in chat, a preview and the dialog.
// Give marker and clip-path references their own document-wide IDs.
function mermaidInstance(xml) {
  const svg = new DOMParser().parseFromString(xml, "image/svg+xml").documentElement;
  if (svg.localName !== "svg") throw new Error("Invalid SVG");
  const prefix = `mm-${++mermaidSerial}-`;
  for (const el of [svg, ...svg.querySelectorAll("*")]) {
    if (el.id) el.id = prefix + el.id;
    for (const attr of el.attributes) {
      if (attr.value.includes("url(#")) attr.value = attr.value.replaceAll("url(#", "url(#" + prefix);
      if (/^aria-(labelledby|describedby)$/.test(attr.name)) attr.value = attr.value.replace(/\S+/g, prefix + "$&");
    }
  }
  return svg;
}

async function copyMermaid(button, source) {
  const ok = await copyPlainText(source);
  button.textContent = tr(ok ? "action.copied" : "fed.copyFailed");
  setTimeout(() => { button.textContent = tr("action.copy"); }, 1600);
}

// Markdown is also inserted by the composer, handoff cards, notes and file
// previews. A connected block hydrates in every host, even from cached HTML,
// without scanning the document or observing unrelated DOM mutations.
if (globalThis.customElements) {
  customElements.define("terrace-mermaid", class extends HTMLElement {
    connectedCallback() {
      this.onclick = (event) => {
        const action = event.target.closest("button")?.dataset.action;
        if (action === "copy") copyMermaid(event.target, this.source);
        if (action === "toggle") {
          if (this.xml) this.showSource(this.querySelector("pre").hidden);
          else this.hydrate();
        }
        if (action === "zoom" || event.target.closest(".md-mermaid-viewport")) {
          event.stopPropagation();
          openMermaidDialog(this.xml, this.source);
        }
      };
      this.onkeydown = (event) => {
        if (event.target.matches(".md-mermaid-viewport") && ["Enter", " "].includes(event.key)) {
          event.preventDefault();
          event.target.click();
        }
      };
      if (this.dataset.mermaidClosed) this.hydrate();
    }

    get source() { return this.querySelector("code.lang-mermaid").textContent; }

    showSource(show) {
      this.querySelector("pre").hidden = !show;
      this.querySelector(".md-mermaid-viewport").hidden = show;
      this.querySelector('[data-action="toggle"]').textContent = tr(show ? "mermaid.diagram" : "mermaid.source");
    }

    async hydrate() {
      const theme = document.documentElement.dataset.theme;
      if (this.dataset.renderedTheme === theme && this.xml) return;
      const toggle = this.querySelector('[data-action="toggle"]');
      const zoom = this.querySelector('[data-action="zoom"]');
      const banner = this.querySelector(".md-mermaid-error");
      banner.hidden = true;
      toggle.disabled = !this.xml;
      try {
        const xml = await cachedMermaid(theme, this.source);
        if (!this.isConnected || theme !== document.documentElement.dataset.theme) return;
        const keepSource = Boolean(this.xml) && !this.querySelector("pre").hidden;
        this.querySelector(".md-mermaid-viewport").replaceChildren(mermaidInstance(xml));
        this.xml = xml;
        this.dataset.renderedTheme = theme;
        this.showSource(keepSource);
        toggle.disabled = zoom.disabled = false;
      } catch {
        if (!this.isConnected || theme !== document.documentElement.dataset.theme) return;
        this.xml = null;
        this.querySelector(".md-mermaid-viewport").replaceChildren();
        this.showSource(true);
        zoom.disabled = true;
        banner.textContent = tr(mermaidLoader ? "mermaid.invalid" : "mermaid.unavailable");
        banner.hidden = false;
        toggle.textContent = tr("mermaid.retry");
        toggle.disabled = false;
      }
    }
  });
}

function refreshMermaidTheme() {
  document.querySelectorAll('terrace-mermaid[data-mermaid-closed="1"]').forEach(block => block.hydrate());
  document.querySelector(".md-mermaid-dialog[open]")?.refreshTheme();
}

function openMermaidDialog(xml, source) {
  const dialog = document.createElement("dialog");
  dialog.className = "md-mermaid-dialog";
  dialog.setAttribute("role", "dialog");
  dialog.setAttribute("aria-modal", "true");
  dialog.setAttribute("aria-label", tr("mermaid.name"));
  const tools = document.createElement("div");
  tools.className = "md-mermaid-tools";
  const stage = document.createElement("div");
  stage.className = "md-mermaid-stage";
  stage.title = tr("mermaid.pan");
  dialog.append(tools, stage);

  let svg = mermaidInstance(xml);
  stage.append(svg);
  let scale = 1, x = 0, y = 0;
  let drag;
  const percent = document.createElement("output");
  function draw() {
    svg.style.transform = `translate(${x}px, ${y}px) scale(${scale})`;
    percent.value = Math.round(scale * 100) + "%";
  }
  function center(fit) {
    const { width, height } = svg.viewBox.baseVal;
    scale = fit ? Math.min(Math.max(1, stage.clientWidth - 24) / width,
      Math.max(1, stage.clientHeight - 24) / height, 2) : 1;
    x = (stage.clientWidth - width * scale) / 2;
    y = (stage.clientHeight - height * scale) / 2;
    draw();
  }
  function zoom(factor, px = stage.clientWidth / 2, py = stage.clientHeight / 2) {
    const next = Math.min(12, Math.max(Math.min(scale, 0.05), scale * factor));
    x = px - (px - x) * next / scale;
    y = py - (py - y) * next / scale;
    scale = next;
    draw();
  }
  function button(key, action, symbol) {
    const btn = document.createElement("button");
    btn.type = "button";
    btn.title = tr(key);
    btn.setAttribute("aria-label", btn.title);
    btn.textContent = symbol || btn.title;
    btn.onclick = () => action(btn);
    tools.append(btn);
    return btn;
  }
  button("image.zoomOut", () => zoom(0.8), "−");
  tools.append(percent);
  button("image.zoomIn", () => zoom(1.25), "+");
  button("image.zoomFit", () => center(true));
  button("image.zoomActual", () => center(false));
  button("mermaid.download", () => triggerSafeDownload({
    filename: "diagram.svg", blob: new Blob([xml], { type: "image/svg+xml" }),
  }));
  button("mermaid.copy", btn => copyMermaid(btn, source), tr("action.copy"));
  button("action.close", () => dialog.close(), "×").autofocus = true;

  stage.addEventListener("wheel", event => {
    event.preventDefault();
    const rect = stage.getBoundingClientRect();
    zoom(event.deltaY < 0 ? 1.15 : 1 / 1.15, event.clientX - rect.left, event.clientY - rect.top);
  }, { passive: false });
  stage.onpointerdown = event => {
    if (!event.isPrimary || event.button !== 0) return;
    stage.setPointerCapture(event.pointerId);
    drag = { x: event.clientX - x, y: event.clientY - y };
  };
  stage.onpointermove = event => {
    if (!drag || !stage.hasPointerCapture(event.pointerId)) return;
    x = event.clientX - drag.x;
    y = event.clientY - drag.y;
    draw();
  };
  stage.onlostpointercapture = () => { drag = null; };
  dialog.onkeydown = event => event.stopPropagation();
  dialog.onclick = event => { if (event.target === dialog) dialog.close(); };
  dialog.refreshTheme = async () => {
    const theme = document.documentElement.dataset.theme;
    try {
      const updated = await cachedMermaid(theme, source);
      if (!dialog.open || theme !== document.documentElement.dataset.theme) return;
      svg = mermaidInstance(updated);
      xml = updated;
      stage.replaceChildren(svg);
      draw();
    } catch {
      // Keep the last usable diagram and download if recoloring fails.
    }
  };
  const resize = new ResizeObserver(() => center(true));
  dialog.onclose = () => {
    resize.disconnect();
    dialog.remove();
  };
  document.body.append(dialog);
  dialog.showModal();
  center(true);
  resize.observe(stage);
}

export { refreshMermaidTheme };
