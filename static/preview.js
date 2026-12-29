/* Workspace file picker, file editor and image preview */
(() => {
  "use strict";

  const { $, escHtml } = window.TerraceDOM;

  window.createTerracePreview = ({
    tr, apiJson, API, openModal, closeModal, getContext, getFileTriggers, closeAllHeaderMenus,
    fmtBytes, workspaceBasename, renderMarkdown, getThreadLookup, bindMessageActions, downloadLink,
    invalidateDocPreviewCache, toast, escPathAttribute, CHEVRON_SVG, FILE_SVG,
  }) => {
    let fpState = null;
    let filePicker = null;
    let imgModalController = null;
    let imgModalReturnFocus = null;

    const IMAGE_ZOOM_STEPS = [0.25, 0.33, 0.5, 0.67, 0.75, 1, 1.25, 1.5, 2, 3, 4];
    const IMAGE_ZOOM_MIN = IMAGE_ZOOM_STEPS[0];
    const IMAGE_ZOOM_MAX = IMAGE_ZOOM_STEPS[IMAGE_ZOOM_STEPS.length - 1];
    const IMAGE_ZOOM_STEP_RATIO = 1.15;

    function renderImagePreviewStageHtml(src, alt) {
      return `
        <div class="preview-img-stage" data-zoom-mode="fit">
          <div class="preview-img-toolbar" role="toolbar" data-i18n-aria="image.zoomControls" aria-label="${escHtml(tr("image.zoomControls"))}">
            <div class="preview-img-zoom-group">
              <button type="button" class="icon-btn preview-img-zoom-btn" data-zoom-action="out" data-i18n-title="image.zoomOut" data-i18n-aria="image.zoomOut" title="${escHtml(tr("image.zoomOut"))}" aria-label="${escHtml(tr("image.zoomOut"))}"><svg class="ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M5 12h14"/></svg></button>
              <span class="preview-img-zoom-level" aria-live="polite">100%</span>
              <button type="button" class="icon-btn preview-img-zoom-btn" data-zoom-action="in" data-i18n-title="image.zoomIn" data-i18n-aria="image.zoomIn" title="${escHtml(tr("image.zoomIn"))}" aria-label="${escHtml(tr("image.zoomIn"))}"><svg class="ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M12 5v14M5 12h14"/></svg></button>
              <button type="button" class="btn btn-ghost btn-xs preview-img-mode-btn is-active" data-zoom-action="fit" data-i18n="image.zoomFit" data-i18n-title="image.zoomFitTitle" title="${escHtml(tr("image.zoomFitTitle"))}" aria-pressed="true">${escHtml(tr("image.zoomFit"))}</button>
              <button type="button" class="btn btn-ghost btn-xs preview-img-mode-btn" data-zoom-action="actual" data-i18n="image.zoomActual" data-i18n-title="image.zoomActualTitle" title="${escHtml(tr("image.zoomActualTitle"))}" aria-pressed="false">${escHtml(tr("image.zoomActual"))}</button>
            </div>
            <span class="preview-img-dims"></span>
          </div>
          <div class="preview-img-wrap" tabindex="0">
            <div class="preview-img-canvas">
              <img class="lightbox-img" src="${escHtml(src)}" alt="${escHtml(alt)}" />
            </div>
          </div>
        </div>
      `;
    }

    function bindImagePreviewStage(stage) {
      if (!stage) return null;
      const wrap = stage.querySelector(".preview-img-wrap");
      const canvas = stage.querySelector(".preview-img-canvas");
      const img = stage.querySelector("img.lightbox-img");
      const btnOut = stage.querySelector('[data-zoom-action="out"]');
      const btnIn = stage.querySelector('[data-zoom-action="in"]');
      const btnFit = stage.querySelector('[data-zoom-action="fit"]');
      const btnActual = stage.querySelector('[data-zoom-action="actual"]');
      const levelEl = stage.querySelector(".preview-img-zoom-level");
      const dimsEl = stage.querySelector(".preview-img-dims");
      if (!wrap || !canvas || !img) return null;

      let mode = "fit";
      let scale = 1;
      let destroyed = false;
      let pan = null;

      const isLoaded = () => Boolean(img.complete && img.naturalWidth > 0 && img.naturalHeight > 0);

      const computeFitScale = () => {
        if (!isLoaded()) return 1;
        // Use the actual CSS size in Fit. During zoom, derive the Fit target
        // from the available space so stepping back can restore Fit mode.
        if (mode === "fit") {
          const width = parseFloat(getComputedStyle(img).width);
          if (width > 0) return width / img.naturalWidth;
        }
        const cs = getComputedStyle(canvas);
        const padX = (parseFloat(cs.paddingLeft) || 0) + (parseFloat(cs.paddingRight) || 0);
        const padY = (parseFloat(cs.paddingTop) || 0) + (parseFloat(cs.paddingBottom) || 0);
        const availW = Math.max(1, wrap.clientWidth - padX);
        const availH = Math.max(1, wrap.clientHeight - padY);
        return Math.min(1, availW / img.naturalWidth, availH / img.naturalHeight);
      };

      const apply = (opts = {}) => {
        if (destroyed) return;
        const loaded = isLoaded();
        if (dimsEl) dimsEl.textContent = loaded ? `${img.naturalWidth} × ${img.naturalHeight}` : "";
        if (!loaded) {
          stage.dataset.zoomMode = "fit";
          stage.dataset.zoomScale = "";
          img.style.width = "";
          img.style.height = "";
          img.removeAttribute("title");
          if (levelEl) levelEl.textContent = "—";
          for (const btn of [btnOut, btnIn, btnFit, btnActual]) {
            if (btn) btn.disabled = true;
          }
          return;
        }

        stage.dataset.zoomMode = mode;

        let prevCenterX = 0;
        let prevCenterY = 0;
        const preserve = Boolean(opts.preserveCenter && mode === "zoom" && wrap.scrollWidth > 0 && wrap.scrollHeight > 0);
        if (preserve) {
          prevCenterX = (wrap.scrollLeft + wrap.clientWidth / 2) / wrap.scrollWidth;
          prevCenterY = (wrap.scrollTop + wrap.clientHeight / 2) / wrap.scrollHeight;
        }

        if (mode === "fit") {
          img.style.width = "";
          img.style.height = "";
          img.title = tr("image.clickToZoom");
          wrap.scrollTop = 0;
          wrap.scrollLeft = 0;
        } else {
          const targetW = Math.max(1, Math.round(img.naturalWidth * scale * 10) / 10);
          const targetH = Math.max(1, Math.round(img.naturalHeight * scale * 10) / 10);
          img.style.width = `${targetW}px`;
          img.style.height = `${targetH}px`;
          img.title = tr("image.clickToFit");
          if (preserve) {
            wrap.scrollLeft = Math.max(0, Math.round(prevCenterX * wrap.scrollWidth - wrap.clientWidth / 2));
            wrap.scrollTop = Math.max(0, Math.round(prevCenterY * wrap.scrollHeight - wrap.clientHeight / 2));
          } else if (opts.resetScroll) {
            wrap.scrollTop = 0;
            wrap.scrollLeft = 0;
          }
        }

        const fitScale = computeFitScale();
        const effectiveScale = mode === "fit" ? fitScale : scale;
        stage.dataset.zoomScale = String(effectiveScale);
        if (levelEl) levelEl.textContent = `${Math.max(1, Math.round(effectiveScale * 100))}%`;
        if (btnFit) {
          btnFit.disabled = false;
          btnFit.classList.toggle("is-active", mode === "fit");
          btnFit.setAttribute("aria-pressed", mode === "fit" ? "true" : "false");
        }
        if (btnActual) {
          const isActual = mode === "zoom" && Math.abs(scale - 1) < 0.005;
          btnActual.disabled = false;
          btnActual.classList.toggle("is-active", isActual);
          btnActual.setAttribute("aria-pressed", isActual ? "true" : "false");
        }
        if (btnIn) btnIn.disabled = effectiveScale >= IMAGE_ZOOM_MAX - 0.005;
        if (btnOut) btnOut.disabled = effectiveScale <= Math.min(IMAGE_ZOOM_MIN, fitScale) + 0.005;
      };

      const setFit = () => {
        mode = "fit";
        apply({ resetScroll: true });
      };

      const setActual = () => {
        if (!isLoaded()) return;
        mode = "zoom";
        scale = 1;
        apply({ resetScroll: true });
      };

      const toggleClickZoom = () => {
        if (!isLoaded()) return;
        if (mode === "fit") {
          const fitScale = computeFitScale();
          mode = "zoom";
          scale = fitScale < 0.95 ? 1 : 2;
          apply({ resetScroll: true });
        } else {
          setFit();
        }
      };

      const zoomIn = () => {
        if (!isLoaded()) return;
        const wasFit = mode === "fit";
        const cur = wasFit ? computeFitScale() : scale;
        const next = IMAGE_ZOOM_STEPS.find((s) => s > cur * IMAGE_ZOOM_STEP_RATIO) ?? IMAGE_ZOOM_MAX;
        mode = "zoom";
        scale = Math.min(IMAGE_ZOOM_MAX, next);
        apply({ resetScroll: wasFit, preserveCenter: !wasFit });
      };

      const zoomOut = () => {
        if (!isLoaded()) return;
        const fitScale = computeFitScale();
        const cur = mode === "fit" ? fitScale : scale;
        if (cur <= Math.min(IMAGE_ZOOM_MIN, fitScale) + 0.005) return;
        const prev = [...IMAGE_ZOOM_STEPS].reverse().find((s) => s < cur / IMAGE_ZOOM_STEP_RATIO);
        if (mode === "zoom" && cur > fitScale * 1.02 && (prev === undefined || prev <= fitScale * 1.05)) {
          setFit();
          return;
        }
        const next = prev ?? IMAGE_ZOOM_MIN;
        if (next >= cur - 0.005) return;
        mode = "zoom";
        scale = Math.max(IMAGE_ZOOM_MIN, next);
        apply({ preserveCenter: true });
      };

      const reset = () => {
        pan = null;
        mode = "fit";
        scale = 1;
        stage.dataset.zoomMode = "fit";
        stage.dataset.zoomScale = "";
        img.style.width = "";
        img.style.height = "";
        wrap.scrollTop = 0;
        wrap.scrollLeft = 0;
        apply();
      };

      const onLoad = () => apply({ resetScroll: mode === "fit" });
      const onError = () => apply();
      // Keep native touch scrolling and trackpad gestures. Capture a mouse drag
      // on the wrap so releasing it never triggers the image's click-to-fit.
      const onPointerDown = (e) => {
        if (mode !== "zoom" || e.pointerType !== "mouse" || e.button !== 0) return;
        if (wrap.scrollWidth <= wrap.clientWidth && wrap.scrollHeight <= wrap.clientHeight) return;
        pan = { id: e.pointerId, x: e.clientX, y: e.clientY, left: wrap.scrollLeft, top: wrap.scrollTop };
        img.setPointerCapture(e.pointerId);
        e.preventDefault();
      };
      const endPan = (e) => {
        if (pan?.id !== e.pointerId) return;
        // The image also loses capture when the drag transfers to the wrap.
        if (e.type === "lostpointercapture" && wrap.hasPointerCapture(e.pointerId)) return;
        pan = null;
      };
      const onPointerMove = (e) => {
        if (pan?.id !== e.pointerId) return;
        if (!(e.buttons & 1) || mode !== "zoom") return endPan(e);
        const dx = e.clientX - pan.x;
        const dy = e.clientY - pan.y;
        if (!wrap.hasPointerCapture(e.pointerId)) {
          if (Math.hypot(dx, dy) < 4) return;
          wrap.setPointerCapture(e.pointerId);
        }
        wrap.scrollLeft = pan.left - dx;
        wrap.scrollTop = pan.top - dy;
      };
      const onImgClick = () => toggleClickZoom();
      const onOutClick = () => zoomOut();
      const onInClick = () => zoomIn();
      const onFitClick = () => setFit();
      const onActualClick = () => setActual();

      img.addEventListener("load", onLoad);
      img.addEventListener("error", onError);
      img.addEventListener("pointerdown", onPointerDown);
      wrap.addEventListener("pointermove", onPointerMove);
      wrap.addEventListener("pointerup", endPan);
      wrap.addEventListener("pointercancel", endPan);
      wrap.addEventListener("lostpointercapture", endPan);
      img.addEventListener("click", onImgClick);
      btnOut?.addEventListener("click", onOutClick);
      btnIn?.addEventListener("click", onInClick);
      btnFit?.addEventListener("click", onFitClick);
      btnActual?.addEventListener("click", onActualClick);

      const ro = typeof ResizeObserver === "function" ? new ResizeObserver(() => apply()) : null;
      ro?.observe(wrap);

      apply();

      return {
        reset,
        sync: () => apply(),
        setFit,
        setActual,
        zoomIn,
        zoomOut,
        toggleClickZoom,
        getState: () => ({ mode, scale, fitScale: computeFitScale() }),
        destroy: () => {
          if (destroyed) return;
          destroyed = true;
          ro?.disconnect();
          img.removeEventListener("load", onLoad);
          img.removeEventListener("error", onError);
          img.removeEventListener("pointerdown", onPointerDown);
          wrap.removeEventListener("pointermove", onPointerMove);
          wrap.removeEventListener("pointerup", endPan);
          wrap.removeEventListener("pointercancel", endPan);
          wrap.removeEventListener("lostpointercapture", endPan);
          img.removeEventListener("click", onImgClick);
          btnOut?.removeEventListener("click", onOutClick);
          btnIn?.removeEventListener("click", onInClick);
          btnFit?.removeEventListener("click", onFitClick);
          btnActual?.removeEventListener("click", onActualClick);
        },
      };
    }

    function getActiveImagePreviewController() {
      if (document.querySelector("dialog[open]")) return null;
      const openModals = document.querySelectorAll(".modal-backdrop:not(.hidden)");
      if (!openModals.length) return null;
      const top = openModals[openModals.length - 1];
      if (top.id === "modal-file-preview") return fpState?.imageController || null;
      if (top.id === "modal-image") return imgModalController;
      return null;
    }

    function fileLineSelection(text, anchor = "") {
      const lines = text.split("\n");
      const range = window.TerraceCode.lineRange(anchor, lines.length);
      if (!range) return null;
      const first = range.first - 1, last = range.last - 1;
      let start = 0;
      for (let i = 0; i < first; i++) start += lines[i].length + 1;
      let end = start + lines[first].length;
      for (let i = first + 1; i <= last; i++) end += lines[i].length + 1;
      return { start, end };
    }

    function indentFileText(text, start, end, outdent) {
      const width = 2;
      if (start === end && !outdent) {
        return { start, end, replacement: " ".repeat(width), selectionStart: start + width, selectionEnd: start + width };
      }
      const lineStart = start ? text.lastIndexOf("\n", start - 1) + 1 : 0;
      const lastSelected = start === end ? end : end - 1;
      const nextNewline = text.indexOf("\n", lastSelected);
      const lineEnd = nextNewline === -1 ? text.length : nextNewline;
      const lines = text.slice(lineStart, lineEnd).split("\n");
      const removed = lines.map((line) => outdent ? line.match(/^(?:\t| {1,2})/)?.[0].length || 0 : 0);
      const replacement = lines.map((line, i) => outdent ? line.slice(removed[i]) : "  " + line).join("\n");
      const insideLast = start === end || end <= lineEnd;
      const selectionStart = outdent ? Math.max(lineStart, start - removed[0]) : start + width;
      const delta = replacement.length - (lineEnd - lineStart);
      const lastLineStart = lineEnd - lines[lines.length - 1].length;
      const selectionEnd = outdent && insideLast
        ? Math.max(end + delta, lastLineStart - removed.slice(0, -1).reduce((sum, n) => sum + n, 0))
        : end + delta;
      return { start: lineStart, end: lineEnd, replacement, selectionStart, selectionEnd };
    }

    const editorText = (text) => text.replace(/\r\n?/g, "\n");
    const isTextPreview = (kind) => kind === "text" || kind === "markdown";

    // Word documents are untrusted. The library builds the page in an inert
    // document, where nothing loads or runs. The sanitizer keeps only
    // allow-listed elements per namespace, removes event handlers and URL
    // attributes, and keeps only allow-listed URL schemes. The markup is then
    // reparsed and sanitized again until it is stable, wrapped in a document
    // with a strict CSP, and loaded from a blob: URL into a frame sandboxed to
    // an opaque origin without scripts.
    const DOCX_PREVIEW_MAX_BYTES = 25 << 20;
    const DOCX_MAX_INFLATED_BYTES = 100 << 20;
    const DOCX_MAX_ENTRIES = 2000;
    const DOCX_VENDOR_SCRIPTS = [
      "static/vendor/docx-preview/jszip.min.js?v=3.10.1",
      "static/vendor/docx-preview/docx-preview.min.js?v=0.4.1",
    ];
    const DOCX_FRAME_SANDBOX = "allow-popups allow-popups-to-escape-sandbox";
    const DOCX_FRAME_CSP = "default-src 'none'; img-src data:; font-src data:; style-src 'unsafe-inline'; "
      + "script-src 'none'; object-src 'none'; frame-src 'none'; media-src 'none'; base-uri 'none'; form-action 'none'";
    // Appended after the document's own styles so these rules win ties.
    const DOCX_FRAME_STYLE = `
      html, body { margin: 0; background: transparent; }
      html { scrollbar-color: rgba(128, 128, 128, .55) transparent; }
      body { overflow-wrap: break-word; }
      .docx-wrapper { background: transparent !important; padding: 20px 16px 4px !important; }
      .docx-wrapper > section.docx { box-shadow: 0 1px 3px rgba(0, 0, 0, .18), 0 0 0 1px rgba(0, 0, 0, .06) !important; margin-bottom: 20px !important; }
      .docx img { max-width: 100%; height: auto; }
      .docx img:not([src]) { visibility: hidden; }
      .docx a[href], .docx a[href] span { color: #0563c1; text-decoration: underline; }
      .terrace-docx-table-scroll { max-width: 100%; overflow-x: auto; padding-bottom: 6px; }
      @media (max-width: 720px) {
        .docx-wrapper { padding: 10px 8px 2px !important; }
        .docx-wrapper > section.docx {
          box-sizing: border-box; align-self: stretch; width: auto !important; max-width: 100%;
          min-width: 0 !important; min-height: 0 !important;
          padding: 20px 16px !important; margin-bottom: 10px !important;
        }
        .docx-wrapper > section.docx > header, .docx-wrapper > section.docx > footer { margin: 0 !important; min-height: 0 !important; }
        .docx table, .docx td, .docx th { width: auto !important; max-width: 100%; }
      }`;
    const DOCX_NS_HTML = "http://www.w3.org/1999/xhtml";
    const DOCX_NS_SVG = "http://www.w3.org/2000/svg";
    const DOCX_NS_MATH = "http://www.w3.org/1998/Math/MathML";
    // Everything docx-preview emits, plus common inline formatting.
    const DOCX_ALLOWED_TAGS = new Map([
      [DOCX_NS_HTML, new Set([
        "a", "article", "b", "br", "col", "colgroup", "div", "em", "footer", "h1", "h2", "h3", "h4", "h5", "h6",
        "header", "hr", "i", "img", "li", "ol", "p", "s", "section", "small", "span", "strong", "style", "sub",
        "sup", "table", "tbody", "td", "tfoot", "th", "thead", "tr", "u", "ul", "wbr",
      ])],
      [DOCX_NS_SVG, new Set([
        "svg", "g", "rect", "ellipse", "circle", "line", "path", "polyline", "polygon", "image", "foreignObject",
        "text", "tspan",
      ])],
      [DOCX_NS_MATH, new Set([
        "math", "mi", "mn", "mo", "ms", "mtext", "mspace", "mrow", "mfrac", "msqrt", "mroot", "msub", "msup",
        "msubsup", "munder", "mover", "munderover", "mtable", "mtr", "mtd", "mstyle", "mpadded", "mphantom",
        "menclose", "semantics",
      ])],
    ]);
    // Elements outside the allow-list are unwrapped, keeping their text,
    // except these, which go with all of their content.
    const DOCX_DROPPED_TAGS = new Set([
      "script", "style", "noscript", "iframe", "frame", "frameset", "object", "embed", "applet", "portal",
      "template", "textarea", "title", "xmp", "noembed", "noframes", "plaintext", "select", "option", "audio",
      "video", "annotation-xml", "set", "animate", "animatemotion", "animatetransform", "discard", "use",
      "handler", "listener", "meta", "link", "base",
    ]);
    const DOCX_URL_ATTRS = new Set([
      "href", "src", "srcset", "action", "formaction", "poster", "background", "data", "codebase", "cite",
      "longdesc", "lowsrc", "dynsrc", "ping", "manifest", "archive", "usemap", "base", "srcdoc",
    ]);
    let docxLibrary = null;

    function isDocxName(name) {
      return /\.docx$/i.test(name || "");
    }

    const docxTooLarge = () => Object.assign(new Error("too large"), { tooLarge: true });

    // Lists the entries of a ZIP archive from its central directory. Sizes the
    // archive declares are not trusted; inflateDocxEntries counts real output.
    function docxZipEntries(buffer) {
      const view = new DataView(buffer);
      const bytes = new Uint8Array(buffer);
      const len = bytes.length;
      let eocd = -1;
      for (let i = len - 22; i >= Math.max(0, len - 22 - 0xffff); i--) {
        if (view.getUint32(i, true) === 0x06054b50) { eocd = i; break; }
      }
      if (eocd < 0) throw new Error("not a ZIP archive");
      const count = view.getUint16(eocd + 10, true);
      if (count > DOCX_MAX_ENTRIES) throw new Error("too many ZIP entries");
      const decoder = new TextDecoder();
      const entries = [];
      let offset = view.getUint32(eocd + 16, true);
      for (let n = 0; n < count; n++) {
        if (offset + 46 > len || view.getUint32(offset, true) !== 0x02014b50) throw new Error("corrupt ZIP directory");
        const flags = view.getUint16(offset + 8, true);
        const method = view.getUint16(offset + 10, true);
        const size = view.getUint32(offset + 20, true);
        const nameLength = view.getUint16(offset + 28, true);
        const local = view.getUint32(offset + 42, true);
        if (offset + 46 + nameLength > len) throw new Error("corrupt ZIP directory");
        if (flags & 1) throw new Error("encrypted ZIP entry");
        if (local + 30 > len || view.getUint32(local, true) !== 0x04034b50) throw new Error("corrupt ZIP entry");
        const start = local + 30 + view.getUint16(local + 26, true) + view.getUint16(local + 28, true);
        if (start + size > len) throw new Error("corrupt ZIP entry");
        entries.push({
          name: decoder.decode(bytes.subarray(offset + 46, offset + 46 + nameLength)),
          method,
          data: bytes.subarray(start, start + size),
        });
        offset += 46 + nameLength + view.getUint16(offset + 30, true) + view.getUint16(offset + 32, true);
      }
      return entries;
    }

    // Inflates every entry with a hard cap on the bytes actually produced, so a
    // small archive cannot expand into gigabytes.
    async function inflateDocxEntries(entries, limit, signal) {
      const files = [];
      let total = 0;
      const tooLarge = () => new Error("document expands beyond the preview limit");
      for (const { name, method, data } of entries) {
        signal?.throwIfAborted();
        if (name.endsWith("/")) continue;
        if (method === 0) {
          total += data.length;
          if (total > limit) throw tooLarge();
          files.push({ name, data });
          continue;
        }
        if (method !== 8) throw new Error("unsupported ZIP compression");
        const reader = new Blob([data]).stream().pipeThrough(new DecompressionStream("deflate-raw")).getReader();
        const chunks = [];
        let size = 0;
        try {
          for (;;) {
            const { done, value } = await reader.read();
            if (done) break;
            signal?.throwIfAborted();
            size += value.length;
            if (total + size > limit) throw tooLarge();
            chunks.push(value);
          }
        } catch (err) {
          await reader.cancel().catch(() => {});
          throw err;
        }
        const out = new Uint8Array(size);
        let at = 0;
        for (const chunk of chunks) {
          out.set(chunk, at);
          at += chunk.length;
        }
        total += size;
        files.push({ name, data: out });
      }
      return files;
    }

    // Reads a response body with the preview size cap enforced while streaming.
    async function readDocxResponse(res, signal) {
      const declared = Number(res.headers.get("Content-Length"));
      if (declared > DOCX_PREVIEW_MAX_BYTES) throw docxTooLarge();
      const reader = res.body.getReader();
      const chunks = [];
      let size = 0;
      try {
        for (;;) {
          const { done, value } = await reader.read();
          if (done) break;
          signal?.throwIfAborted();
          size += value.length;
          if (size > DOCX_PREVIEW_MAX_BYTES) throw docxTooLarge();
          chunks.push(value);
        }
      } catch (err) {
        await reader.cancel().catch(() => {});
        throw err;
      }
      const out = new Uint8Array(size);
      let at = 0;
      for (const chunk of chunks) {
        out.set(chunk, at);
        at += chunk.length;
      }
      return out.buffer;
    }

    // Only absolute web and mail links survive. Chrome does not navigate a
    // blob: document in an opaque-origin frame, not even to a fragment, so
    // bookmark links lose their href and read as plain text.
    function safeDocxHref(value) {
      const raw = String(value ?? "").trim();
      if (!raw || raw.startsWith("#")) return null;
      let url;
      try {
        url = new URL(raw);
      } catch {
        return null;
      }
      return ["http:", "https:", "mailto:"].includes(url.protocol) ? url.href : null;
    }

    // Raster images only; SVG documents are not passed through.
    function safeDocxImage(value) {
      const raw = String(value ?? "").trim();
      return /^data:image\/(?:png|jpe?g|gif|webp|bmp|avif)[;,]/i.test(raw) ? raw : null;
    }

    // The frame CSP already blocks remote loads; this also removes them from the
    // markup and keeps "<" out of style text, which is not escaped when serialized.
    function sanitizeDocxCss(text) {
      return String(text ?? "")
        .replace(/</g, "\\3c ")
        .replace(/@import\b[^;]*;?/gi, "")
        .replace(/\b(?:url|image-set|image|cross-fade|-webkit-image-set|src)\(\s*(["']?)([^)]*?)\1\s*\)/gi,
          (match, quote, value) => /^data:/i.test(value.trim()) ? match : "none")
        .replace(/\bexpression\s*\(/gi, "none(");
    }

    function sanitizeDocxAttributes(node, tag) {
      for (const attr of [...node.attributes]) {
        const name = attr.name.toLowerCase();
        const local = attr.localName.toLowerCase();
        if (local.startsWith("on") || local === "target" || local === "rel" || name.startsWith("xml:") || name === "xmlns:xlink") {
          node.removeAttribute(attr.name);
        } else if (local === "style") {
          node.setAttribute(attr.name, sanitizeDocxCss(attr.value));
        } else if (/url\s*\(\s*["']?(?!#)/i.test(attr.value)) {
          // SVG paint attributes from VML shapes may only reference the document itself.
          node.removeAttribute(attr.name);
        } else if (DOCX_URL_ATTRS.has(local)) {
          // Links keep a plain href only; images keep href, xlink:href or src.
          let safe = null;
          if (tag === "a" && name === "href") safe = safeDocxHref(attr.value);
          else if ((tag === "img" && name === "src") || (tag === "image" && local === "href")) safe = safeDocxImage(attr.value);
          if (safe === null) node.removeAttribute(attr.name);
          else if (safe !== attr.value) node.setAttribute(attr.name, safe);
        }
      }
      if (tag === "a" && /^(?:https?|mailto):/i.test(node.getAttribute("href") || "")) {
        node.setAttribute("target", "_blank");
        node.setAttribute("rel", "noopener noreferrer");
      }
    }

    function sanitizeDocxTree(root) {
      const doomed = [];
      const unwrap = [];
      const walker = root.ownerDocument.createTreeWalker(root, NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_COMMENT
        | NodeFilter.SHOW_PROCESSING_INSTRUCTION | NodeFilter.SHOW_CDATA_SECTION);
      for (let node = walker.nextNode(); node; node = walker.nextNode()) {
        if (node.nodeType !== Node.ELEMENT_NODE) {
          doomed.push(node);
          continue;
        }
        const tag = node.localName;
        if (!DOCX_ALLOWED_TAGS.get(node.namespaceURI)?.has(tag)) {
          (DOCX_DROPPED_TAGS.has(tag.toLowerCase()) ? doomed : unwrap).push(node);
          if (doomed.at(-1) === node) continue;
        }
        if (tag === "style") node.textContent = sanitizeDocxCss(node.textContent);
        sanitizeDocxAttributes(node, tag);
      }
      for (const node of doomed) node.remove();
      for (const node of unwrap.reverse()) {
        if (node.isConnected || node.parentNode) node.replaceWith(...node.childNodes);
      }
    }

    // Wide tables scroll on their own instead of widening the page on phones.
    // VML drawings get width/height attributes from a layout pass the inert
    // document cannot do; their inline style already sizes them.
    function prepareDocxLayout(root) {
      for (const table of root.querySelectorAll("table")) {
        if (table.parentElement?.classList.contains("terrace-docx-table-scroll")) continue;
        const scroller = root.ownerDocument.createElement("div");
        scroller.className = "terrace-docx-table-scroll";
        table.replaceWith(scroller);
        scroller.appendChild(table);
      }
      for (const svg of root.querySelectorAll("svg[style]")) {
        if (/\bwidth\s*:/i.test(svg.getAttribute("style")) && /\bheight\s*:/i.test(svg.getAttribute("style"))) {
          svg.removeAttribute("width");
          svg.removeAttribute("height");
        }
      }
    }

    // The frame parses the markup again. Reparse and sanitize until the result
    // no longer changes, so what the frame builds is what was sanitized.
    function settleDocxMarkup(markup) {
      for (let round = 0; round < 4; round++) {
        const doc = new DOMParser().parseFromString(`<!doctype html><html><head></head><body>${markup}</body></html>`, "text/html");
        sanitizeDocxTree(doc.body);
        const next = doc.body.innerHTML;
        if (next === markup) return markup;
        markup = next;
      }
      throw new Error("document markup does not settle");
    }

    function docxFrameHtml(markup) {
      return '<!doctype html><html><head><meta charset="utf-8">'
        + `<meta http-equiv="Content-Security-Policy" content="${escHtml(DOCX_FRAME_CSP)}">`
        + '<meta http-equiv="x-dns-prefetch-control" content="off">'
        + '<meta name="referrer" content="no-referrer">'
        + '<meta name="viewport" content="width=device-width, initial-scale=1">'
        + `</head><body>${markup}<style>${DOCX_FRAME_STYLE}</style></body></html>`;
    }

    function loadScriptOnce(src) {
      return new Promise((resolve, reject) => {
        const script = document.createElement("script");
        script.src = src;
        script.async = false;
        script.onload = resolve;
        script.onerror = () => reject(new Error(`Failed to load ${src}`));
        document.head.appendChild(script);
      });
    }

    function loadDocxLibrary() {
      if (!docxLibrary) {
        docxLibrary = (async () => {
          for (const src of DOCX_VENDOR_SCRIPTS) await loadScriptOnce(src);
          if (typeof window.docx?.renderAsync !== "function") throw new Error("docx renderer unavailable");
          return window.docx;
        })();
        docxLibrary.catch(() => { docxLibrary = null; });
      }
      return docxLibrary;
    }

    // Builds nodes in an inert document: nothing loads or runs while the
    // library assembles the page.
    function inertDocxFactory(doc) {
      const h = (elem) => {
        if (typeof elem === "string") return doc.createTextNode(elem);
        if (elem instanceof Node) return elem;
        const { ns, tagName, className, style, children, ...props } = elem;
        if (tagName === "#fragment") {
          const fragment = doc.createDocumentFragment();
          children?.forEach((child) => fragment.appendChild(h(child)));
          return fragment;
        }
        if (tagName === "#comment") return doc.createComment("");
        const result = ns ? doc.createElementNS(ns, tagName) : doc.createElement(tagName);
        if (className) result.setAttribute("class", className);
        if (style) {
          if (typeof style === "string") result.setAttribute("style", style);
          else Object.assign(result.style, style);
        }
        for (const [key, value] of Object.entries(props)) {
          if (value !== undefined) result[key] = value;
        }
        children?.forEach((child) => result.appendChild(h(child)));
        return result;
      };
      return h;
    }

    // Returns the full HTML document for the preview frame.
    async function renderDocxContent(buffer, signal) {
      let entries = docxZipEntries(buffer);
      buffer = null;
      const docx = await loadDocxLibrary();
      signal?.throwIfAborted();
      let files = await inflateDocxEntries(entries, DOCX_MAX_INFLATED_BYTES, signal);
      entries = null;
      // The renderer reads only the bytes counted above, repacked without compression.
      let zip = new window.JSZip();
      for (const { name, data } of files) zip.file(name, data, { binary: true, createFolders: false });
      files = null;
      let packed = await zip.generateAsync({ type: "arraybuffer", compression: "STORE" });
      zip = null;
      signal?.throwIfAborted();
      const inert = document.implementation.createHTMLDocument("");
      const styles = inert.createElement("div");
      const body = inert.createElement("div");
      const rendering = docx.renderAsync(packed, body, styles, {
        h: inertDocxFactory(inert),
        useBase64URL: true,
        renderAltChunks: false,
        renderComments: false,
        renderChanges: false,
        experimental: false,
        ignoreLastRenderedPageBreak: true,
      });
      packed = null;
      await rendering;
      signal?.throwIfAborted();
      sanitizeDocxTree(styles);
      sanitizeDocxTree(body);
      prepareDocxLayout(body);
      if (!body.textContent.trim() && !body.querySelector("img, svg, table")) throw new Error("document is empty");
      const markup = settleDocxMarkup(styles.innerHTML + body.innerHTML);
      return docxFrameHtml(markup);
    }

    function mountDocxFrame(body, file) {
      const frame = document.createElement("iframe");
      frame.className = "preview-docx-frame";
      frame.title = file.info.name || "";
      frame.setAttribute("sandbox", DOCX_FRAME_SANDBOX);
      frame.setAttribute("referrerpolicy", "no-referrer");
      frame.addEventListener("load", () => { frame.dataset.ready = "1"; }, { once: true });
      frame.src = file.docx.url;
      const wrap = document.createElement("div");
      wrap.className = "preview-docx-wrap";
      wrap.appendChild(frame);
      body.replaceChildren(wrap);
    }

    function releaseDocxPreview(file) {
      file?.docxAbort?.abort();
      if (file?.docx?.url) URL.revokeObjectURL(file.docx.url);
    }

    async function loadDocxPreview(file) {
      const { info } = file;
      const abort = new AbortController();
      const { signal } = abort;
      file.docxAbort = abort;
      try {
        if (info.size_bytes > DOCX_PREVIEW_MAX_BYTES) throw docxTooLarge();
        const res = await fetch(API(info.download_url || info.raw_url), { credentials: "same-origin", signal });
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        const html = await renderDocxContent(await readDocxResponse(res, signal), signal);
        signal.throwIfAborted();
        file.docx = { url: URL.createObjectURL(new Blob([html], { type: "text/html;charset=utf-8" })) };
      } catch (err) {
        file.docx = { error: err?.tooLarge ? "preview.docxTooLarge" : "preview.docxFailed" };
      }
      if (fpState === file) renderFilePreviewBody();
    }

    function normalizeFileInfo(info) {
      return {
        ...info,
        editable: info.editable ?? (isTextPreview(info.preview_kind) && !info.truncated),
        outside_workspace: info.outside_workspace ?? false,
      };
    }

    function parseFileJson(text) {
      // JSON.parse rounds int64 timestamps. Convert the raw number tokens to
      // strings before parsing, skipping every complete JSON string value.
      return JSON.parse(text.replace(/"mtime_ns"(\s*:\s*)(-?\d+)(?=\s*[,}])|"(?:[^"\\]|\\.)*"/g,
        (token, separator, value) => value === undefined ? token : '"mtime_ns"' + separator + JSON.stringify(value)));
    }

    function fileWritePayload(file, force) {
      const lineEndings = file.contentText.match(/\r\n|\r|\n/g) || [];
      let lineIndex = 0;
      const payload = {
        path: file.path,
        content: file.draft.replace(/\n/g, () => lineEndings[lineIndex++] || lineEndings[0] || "\n"),
        thread_id: file.threadId || "",
        force,
        create: file.create,
      };
      if (!file.create && file.info.sha256) payload.expected_sha256 = file.info.sha256;
      const json = JSON.stringify(payload);
      const version = file.info.mtime_ns ?? "";
      if (file.create || !/^-?\d+$/.test(version)) return json;
      return json.slice(0, -1) + ',"expected_mtime_ns":' + version + "}";
    }

    function fileConflict(error) {
      if (error.status !== 409 || error.data?.conflict !== true) return null;
      return error.data.current || error.data.file || error.data;
    }

    function isFileDirty() {
      return Boolean(fpState?.editing && fpState.draft !== editorText(fpState.contentText));
    }

    function canDiscardFileDraft() {
      return !fpState?.saving && (!isFileDirty() || confirm(tr("preview.discard")));
    }

    function fileRoute(projectId, action, params) {
      return `/api/projects/${projectId}/files/${action}${params ? "?" + new URLSearchParams(params) : ""}`;
    }

    function getFileInfo(file) {
      const params = { path: file.path };
      if (file.literal) params.literal = "1";
      if (file.threadId) params.thread_id = file.threadId;
      return apiJson(fileRoute(file.projectId, "info", params), {}, parseFileJson);
    }

    function applyFileInfo(file, data) {
      file.info = normalizeFileInfo({
        ...file.info,
        ...data,
        line_anchor: file.info?.line_anchor || data.line_anchor,
      });
      if (data.path) {
        file.path = data.path;
        file.literal = true;
      }
      file.contentText = file.info.content_text ?? "";
      file.draft = editorText(file.contentText);
    }

    function renderFilePreviewMeta() {
      const { path, info, create } = fpState;
      const meta = info
        ? [info.rel_path || path, create ? tr("preview.newFile") : fmtBytes(info.size_bytes), info.mime_type]
        : [path];
      if (info?.line_anchor) meta.push("#" + info.line_anchor.replace(/^#/, ""));
      $("fp-meta-text").textContent = meta.filter(Boolean).join("  ·  ");
      $("fp-meta").title = path;
      $("fp-title-text").textContent = info?.name || fpState.label || workspaceBasename(path);
      $("fp-outside").classList.toggle("hidden", !info?.outside_workspace);
      // Chat attachments have no workspace path to copy.
      $("fp-copy-path").classList.toggle("hidden", Boolean(fpState.attachment));
    }

    function updateFileDraftControls() {
      const { editing, saving, conflict, create } = fpState;
      const dirty = isFileDirty();
      $("fp-dirty").classList.toggle("hidden", !dirty);
      $("fp-conflict-banner").classList.toggle("hidden", !conflict);
      $("fp-save-btn").disabled = Boolean(saving || conflict || (!dirty && !create));
      $("fp-cancel-edit-btn").disabled = saving;
      $("fp-reload-btn").disabled = saving;
      $("fp-overwrite-btn").disabled = saving;
      const editor = $("fp-editor");
      if (editing && editor) editor.readOnly = saving;
    }

    async function showModelPreview(file, body, url) {
      const placeholder = document.createElement("div");
      placeholder.className = "preview-state-box";
      placeholder.textContent = tr("preview.loading");
      body.replaceChildren(placeholder);
      try {
        const { mountModel3DViewer } = await import("./model3d-viewer.js");
        if (file !== fpState || !body.contains(placeholder)) return;
        const root = document.documentElement;
        const viewer = mountModel3DViewer(body, {
          url, filename: file.info.name, theme: root.dataset.theme, t: tr,
        });
        const observer = new MutationObserver(() => viewer.setTheme(root.dataset.theme));
        observer.observe(root, { attributeFilter: ["data-theme"] });
        file.disposeModel = () => {
          observer.disconnect();
          viewer.dispose();
        };
      } catch {
        placeholder.textContent = tr("model3d.error");
      }
    }

    function renderFilePreviewBody() {
      const body = $("fp-body");
      const { info, editing, editPreview, showRawMd, draft, contentText } = fpState;
      fpState.imageController?.destroy();
      fpState.imageController = null;
      fpState.disposeModel?.();
      fpState.disposeModel = null;
      const kind = info?.preview_kind;
      body.classList.toggle("is-image-preview", Boolean(info && kind === "image" && !editing));
      const markdown = kind === "markdown";
      const toggleBtn = $("fp-toggle-md");
      const openNew = $("fp-open-new");
      const dl = $("fp-download");

      $("fp-edit-btn").classList.toggle("hidden", !info?.editable || editing);
      $("fp-save-btn").classList.toggle("hidden", !editing);
      $("fp-cancel-edit-btn").classList.toggle("hidden", !editing);
      $("fp-copy-text").classList.toggle("hidden", !isTextPreview(kind));
      toggleBtn.classList.toggle("hidden", !markdown);
      const showRendered = markdown && (editing ? editPreview : !showRawMd);
      toggleBtn.textContent = editing
        ? (editPreview ? tr("preview.edit") : tr("preview.showRendered"))
        : (showRawMd ? tr("preview.showRendered") : tr("preview.showSource"));

      const rawUrl = info?.raw_url ? API(info.raw_url) : "";
      const dlUrl = info?.download_url ? API(info.download_url) : "";
      openNew.classList.toggle("hidden", !rawUrl || !["pdf", "image", "video"].includes(kind));
      dl.classList.toggle("hidden", !dlUrl);
      if (rawUrl) openNew.href = rawUrl;
      if (dlUrl) {
        dl.href = dlUrl;
        dl.download = info.name;
      } else {
        dl.removeAttribute("href");
      }

      if (!info) {
        body.innerHTML = `<div class="preview-state-box">${escHtml(tr("preview.loading"))}</div>`;
      } else if (editing && !editPreview) {
        const editor = $("fp-editor-template").content.firstElementChild.cloneNode(true);
        editor.value = draft;
        editor.setAttribute("aria-label", tr("preview.editorAria"));
        editor.addEventListener("input", () => {
          fpState.draft = editor.value;
          updateFileDraftControls();
        });
        editor.addEventListener("keydown", (event) => {
          if (event.key !== "Tab" || event.ctrlKey || event.metaKey || event.altKey || event.isComposing || editor.readOnly) return;
          event.preventDefault();
          const edit = indentFileText(editor.value, editor.selectionStart, editor.selectionEnd, event.shiftKey);
          editor.setRangeText(edit.replacement, edit.start, edit.end);
          editor.setSelectionRange(edit.selectionStart, edit.selectionEnd);
          fpState.draft = editor.value;
          updateFileDraftControls();
        });
        body.replaceChildren(editor);
      } else if (kind === "model3d") {
        void showModelPreview(fpState, body, rawUrl);
      } else if (kind === "pdf") {
        body.innerHTML = `
          <div class="preview-pdf-wrap">
            <div class="preview-pdf-tip mobile-only">${escHtml(tr("preview.pdfMobileTip"))}</div>
            <iframe class="preview-pdf-frame" src="${escHtml(rawUrl)}" title="${escHtml(info.name)}"></iframe>
          </div>
        `;
      } else if (kind === "image") {
        body.innerHTML = renderImagePreviewStageHtml(rawUrl, info.name);
        fpState.imageController = bindImagePreviewStage(body.querySelector(".preview-img-stage"));
      } else if (kind === "video") {
        body.innerHTML = `<div class="preview-video-wrap"><video class="preview-video" controls playsinline preload="metadata" src="${escHtml(rawUrl)}" controlslist="nodownload" aria-label="${escHtml(info.name)}"></video></div>`;
      } else if (isTextPreview(kind)) {
        const filePath = info.path || "";
        const mediaContext = {
          projectId: fpState.projectId,
          threadId: fpState.threadId,
          directory: filePath.slice(0, filePath.lastIndexOf("/") + 1),
        };
        const trunc = info.truncated ? `<div class="preview-trunc-note">${escHtml(tr("preview.truncated"))}</div>` : "";
        body.innerHTML = showRendered
          ? `${trunc}<div class="preview-md-wrap md-body">${renderMarkdown(editing ? draft : contentText, getThreadLookup(), mediaContext)}</div>`
          : `${trunc}${window.TerraceCode.renderFile(contentText, info)}`;
        if (showRendered) bindMessageActions(body, fpState);
        else if (info.line_anchor) {
          const viewer = body.querySelector(".code-viewer");
          const target = viewer.querySelector(".is-target");
          if (target) requestAnimationFrame(() => {
            if (viewer.isConnected) viewer.scrollTop = target.offsetTop - viewer.clientHeight / 4;
          });
        }
      } else if (kind === "docx" && fpState.docx?.url) {
        mountDocxFrame(body, fpState);
      } else if (kind === "docx" && !fpState.docx) {
        fpState.docx = { loading: true };
        body.innerHTML = `<div class="preview-state-box">${escHtml(tr("preview.loading"))}</div>`;
        void loadDocxPreview(fpState);
      } else if (kind === "docx" && fpState.docx.loading) {
        body.innerHTML = `<div class="preview-state-box">${escHtml(tr("preview.loading"))}</div>`;
      } else {
        const hint = kind === "docx" ? fpState.docx.error : "preview.binaryHint";
        body.innerHTML = `
          <div class="preview-state-box">
            <div>${escHtml(tr(hint))}</div>
            ${dlUrl ? downloadLink(dlUrl, info.name) : ""}
          </div>
        `;
      }
      updateFileDraftControls();
    }

    function focusFileEditor(selection) {
      const editor = $("fp-editor");
      if (!editor) return;
      editor.focus({ preventScroll: true });
      if (selection) {
        editor.setSelectionRange(selection.start, selection.end);
        const lineIndex = editor.value.slice(0, selection.start).split("\n").length - 1;
        editor.scrollTop = selection.scrollTop ?? lineIndex * parseFloat(getComputedStyle(editor).lineHeight);
      }
    }

    function beginFileEdit() {
      if (!fpState?.info?.editable) return;
      fpState.editing = true;
      fpState.editPreview = false;
      fpState.draft = editorText(fpState.contentText);
      renderFilePreviewBody();
      focusFileEditor(fileLineSelection(fpState.draft, fpState.info.line_anchor));
    }

    async function openFilePreview(filePath, label = "", context = {}) {
      const projectId = "projectId" in context ? context.projectId : getContext().projectId;
      if (!projectId || !filePath) return false;
      const returnFocus = context.returnFocus || fpState?.returnFocus || document.activeElement;
      if (fpState && !closeModal("modal-file-preview")) return false;
      const file = {
        projectId,
        threadId: context.threadId ?? getContext().threadId,
        returnFocus,
        path: filePath,
        literal: context.literal || context.create,
        label,
        info: null,
        contentText: "",
        draft: "",
        editing: false,
        editPreview: false,
        showRawMd: false,
        saving: false,
        create: false,
        conflict: null,
        attachment: Boolean(context.info),
      };
      fpState = file;
      if (context.info) applyFileInfo(file, context.info);
      renderFilePreviewMeta();
      renderFilePreviewBody();
      openModal("modal-file-preview");
      $("fp-title").focus();
      if (context.info) return true;
      try {
        const info = await getFileInfo(file);
        if (fpState !== file) return false;
        applyFileInfo(file, info);
        renderFilePreviewMeta();
        renderFilePreviewBody();
        if (context.create) toast(tr("openFile.alreadyExists"));
      } catch (err) {
        if (fpState !== file) return false;
        if (context.create && err.status === 404) {
          const markdown = /\.(?:md|markdown)$/i.test(filePath);
          file.create = true;
          applyFileInfo(file, {
            name: workspaceBasename(filePath),
            preview_kind: markdown ? "markdown" : "text",
            editable: true,
            outside_workspace: Boolean(context.outsideWorkspace || err.data?.outside_workspace),
          });
          renderFilePreviewMeta();
          beginFileEdit();
        } else {
          $("fp-body").innerHTML = `
            <div class="preview-state-box">
              <div>${escHtml(tr("preview.unavailable", { msg: err.message }))}</div>
              <code style="font-size:11.5px;word-break:break-all">${escHtml(filePath)}</code>
            </div>
          `;
        }
      }
      return true;
    }

    function getFileEditorSelection() {
      const editor = $("fp-editor");
      if (editor) return { start: editor.selectionStart, end: editor.selectionEnd, scrollTop: editor.scrollTop };
      return fpState.selection;
    }

    async function saveFilePreview(force = false) {
      const file = fpState;
      if (!file?.editing || file.saving || (file.conflict && !force) || (!isFileDirty() && !file.create && !force)) return;
      file.saving = true;
      updateFileDraftControls();
      try {
        const body = fileWritePayload(file, force);
        const saved = await apiJson(fileRoute(file.projectId, "content"), { method: "PUT", body }, parseFileJson);
        const selection = getFileEditorSelection();
        const info = saved.file || saved;
        applyFileInfo(file, { ...info, content_text: info.content_text ?? JSON.parse(body).content });
        file.create = false;
        file.conflict = null;
        renderFilePreviewMeta();
        const editor = $("fp-editor");
        if (editor && editor.value !== file.draft) editor.value = file.draft;
        if (editor) focusFileEditor(selection);
        else $("fp-toggle-md").focus();
        invalidateDocPreviewCache(file.projectId, file.path);
        toast(tr("preview.saved"));
      } catch (err) {
        const conflict = fileConflict(err);
        if (conflict) {
          file.conflict = conflict;
        } else {
          toast(tr("preview.saveFailed", { msg: err.message }));
        }
      } finally {
        file.saving = false;
        updateFileDraftControls();
        if (file.conflict) $("fp-reload-btn").focus();
      }
    }

    async function reloadFilePreview() {
      const file = fpState;
      if (!file?.conflict || file.saving) return;
      file.saving = true;
      updateFileDraftControls();
      try {
        const latest = await getFileInfo(file);
        const lineAnchor = file.info.line_anchor;
        file.info = null;
        applyFileInfo(file, { ...latest, line_anchor: lineAnchor || latest.line_anchor });
        file.create = false;
        file.conflict = null;
        file.editing = file.editing && file.info.editable;
        renderFilePreviewMeta();
        renderFilePreviewBody();
        if ($("fp-editor")) focusFileEditor(fileLineSelection(file.draft, file.info.line_anchor));
        else $("fp-title").focus();
      } catch (err) {
        toast(tr("preview.unavailable", { msg: err.message }));
      } finally {
        file.saving = false;
        updateFileDraftControls();
      }
    }

    function cancelFileEdit() {
      if (!fpState || !canDiscardFileDraft()) return;
      if (fpState.create) {
        // The discard was already confirmed.
        fpState.editing = false;
        closeModal("modal-file-preview");
        return;
      }
      fpState.editing = false;
      fpState.conflict = null;
      renderFilePreviewBody();
      $("fp-edit-btn").focus();
    }

    function splitPickerPath(input) {
      const path = input.trim();
      if (path === "~" || path === "." || path === "..") return { dir: path, filter: "" };
      const slash = path.lastIndexOf("/");
      return { dir: slash === -1 ? "." : path.slice(0, slash) || "/", filter: path.slice(slash + 1) };
    }

    function renderOpenFileList() {
      const picker = filePicker;
      const list = $("open-file-list");
      const path = $("open-file-input").value.trim();
      $("btn-open-file-go").disabled = !path;
      const knownEntry = !picker.loading && !picker.error && picker.entries.some((entry) => entry.name === picker.filter);
      $("btn-open-file-create").disabled = !path || path.endsWith("/") || ["~", ".", ".."].includes(path) || knownEntry;
      $("open-file-dir").textContent = picker.actualDir || picker.dir;
      $("open-file-dir").title = picker.actualDir || picker.dir;
      list.setAttribute("aria-busy", String(picker.loading));
      if (picker.loading || picker.error) {
        const msg = picker.loading ? tr("openFile.loading") : tr("openFile.listFailed", { msg: picker.error });
        list.innerHTML = `<p class="picker-empty" role="status">${escHtml(msg)}</p>`;
        return;
      }
      const filter = picker.filter.toLowerCase();
      const matches = picker.entries.filter((entry) => entry.name.toLowerCase().includes(filter));
      const row = (path, name, directory, aria = name) => `<button type="button" class="open-file-entry" ${directory ? "data-directory" : "data-file"}="${escPathAttribute(path)}" aria-label="${escHtml(aria)}"><span class="open-file-entry-icon" aria-hidden="true">${directory ? CHEVRON_SVG : FILE_SVG}</span><span>${escHtml(name)}</span></button>`;
      list.innerHTML = (picker.parent ? row(picker.parent, "..", true, tr("openFile.parent")) : "")
        + matches.map((entry) => row(entry.path, entry.name, entry.is_dir)).join("")
        + (matches.length ? "" : `<p class="picker-empty">${escHtml(tr("openFile.empty"))}</p>`);
    }

    async function listOpenFiles(picker, params) {
      try {
        const result = await apiJson(fileRoute(picker.projectId, "list", params));
        if (filePicker !== picker || picker.request !== params) return;
        picker.actualDir = result.dir || params.dir;
        picker.parent = result.parent;
        picker.entries = result.entries || [];
        picker.outsideWorkspace = result.outside_workspace === true;
      } catch (err) {
        if (filePicker !== picker || picker.request !== params) return;
        picker.error = err.message;
      } finally {
        if (filePicker === picker && picker.request === params) {
          picker.loading = false;
          renderOpenFileList();
        }
      }
    }

    function updateOpenFilePath(immediate = false) {
      const picker = filePicker;
      const { dir, filter } = splitPickerPath($("open-file-input").value);
      picker.filter = filter;
      if (dir !== picker.dir || (immediate && picker.error)) {
        clearTimeout(picker.timer);
        const params = { dir };
        if (picker.threadId) params.thread_id = picker.threadId;
        Object.assign(picker, { dir, loading: true, actualDir: "", error: "", outsideWorkspace: false, request: params });
        if (immediate) void listOpenFiles(picker, params);
        else picker.timer = setTimeout(() => listOpenFiles(picker, params), 160);
      }
      renderOpenFileList();
    }

    function navigateOpenFileDirectory(dir) {
      const input = $("open-file-input");
      input.value = dir.replace(/\/?$/, "/");
      input.focus();
      updateOpenFilePath(true);
    }

    function visibleOpenFileTrigger() {
      return getFileTriggers().find((btn) => btn.checkVisibility?.()) || $("btn-open-file");
    }

    function openQuickFilePicker(options = {}) {
      const context = getContext();
      if (!context.projectId) return;
      closeAllHeaderMenus();
      const otherModal = document.querySelector(".modal-backdrop:not(.hidden):not(#modal-file-preview):not(#modal-open-file):not(#project-page)");
      if (otherModal && otherModal.id !== "modal-quickjump") return;
      if (otherModal) closeModal(otherModal.id);
      if (filePicker) {
        $("open-file-input").focus();
        return;
      }
      const returnFocus = options.returnFocus || fpState?.returnFocus || (otherModal ? visibleOpenFileTrigger() : document.activeElement);
      if (fpState && !closeModal("modal-file-preview")) return;
      const threadId = options.threadId !== undefined ? options.threadId : context.pickerThreadId;
      filePicker = {
        projectId: context.projectId,
        threadId,
        workspace: options.workspace || context.workspace,
        returnFocus,
        entries: [],
      };
      for (const btn of getFileTriggers()) btn.classList.add("is-active");
      $("open-file-input").value = "";
      openModal("modal-open-file");
      $("open-file-input").focus();
      updateOpenFilePath(true);
    }

    function openPickedFile(path, create = false, literal = false) {
      if (!filePicker || !path) return;
      const { projectId, threadId, returnFocus, outsideWorkspace, dir } = filePicker;
      const context = {
        projectId, threadId, returnFocus, create, literal,
        outsideWorkspace: outsideWorkspace && splitPickerPath(path).dir === dir,
      };
      closeModal("modal-open-file");
      void openFilePreview(path, "", context);
    }

    function canPreviewAttachment(att) {
      return isDocxName(att?.filename) && att.size_bytes <= DOCX_PREVIEW_MAX_BYTES;
    }

    // Chat attachments have no workspace path; preview them from the upload route.
    function openAttachmentPreview(att, { projectId, threadId, returnFocus } = {}) {
      projectId ||= getContext().projectId;
      if (!projectId || !canPreviewAttachment(att)) return Promise.resolve(false);
      const url = `/api/projects/${encodeURIComponent(projectId)}/uploads/${encodeURIComponent(att.id)}`;
      return openFilePreview(att.filename, att.filename, {
        projectId, threadId, returnFocus,
        info: {
          name: att.filename, rel_path: att.filename, size_bytes: att.size_bytes, mime_type: att.mime_type || "",
          preview_kind: "docx", raw_url: url, download_url: `${url}?download=1`, editable: false,
        },
      });
    }

    let gallery = [];
    let imageIndex = 0;
    let swipeStart = null;

    function showImage(index) {
      imageIndex = Math.max(0, Math.min(index, gallery.length - 1));
      const item = gallery[imageIndex];
      const title = item.title || tr("image.modalTitle");
      $("img-modal-title").textContent = title;
      const image = $("img-modal-preview");
      imgModalController?.reset();
      image.alt = title;
      image.src = item.url;
      $("img-modal-download").href = item.dl;
      $("img-modal-download").download = item.title || "image";
      const counter = $("img-modal-counter");
      counter.classList.toggle("hidden", gallery.length <= 1);
      counter.textContent = `${imageIndex + 1} / ${gallery.length}`;
      const prev = $("img-modal-prev");
      const next = $("img-modal-next");
      for (const button of [prev, next]) {
        button.classList.toggle("hidden", gallery.length <= 1);
        button.disabled = button === prev ? imageIndex === 0 : imageIndex === gallery.length - 1;
        button.setAttribute("aria-disabled", String(button.disabled));
      }
      imgModalController?.sync();
    }

    function stepImage(delta) {
      if (gallery[imageIndex + delta]) showImage(imageIndex + delta);
    }

    function onImageKey(event) {
      if (gallery.length < 2 || event.defaultPrevented || event.isComposing ||
          event.ctrlKey || event.metaKey || event.altKey || event.shiftKey ||
          !["ArrowLeft", "ArrowRight"].includes(event.key) ||
          event.target.closest("textarea, input, select, [contenteditable]") ||
          getActiveImagePreviewController() !== imgModalController) return;
      event.preventDefault();
      stepImage(event.key === "ArrowLeft" ? -1 : 1);
    }

    function bindGallery(stage) {
      $("img-modal-prev").addEventListener("click", () => stepImage(-1));
      $("img-modal-next").addEventListener("click", () => stepImage(1));
      stage.addEventListener("touchstart", event => {
        swipeStart = gallery.length > 1 && stage.dataset.zoomMode === "fit" &&
          event.touches.length === 1 && !event.target.closest(".preview-img-toolbar")
          ? event.touches[0] : null;
      }, { passive: true });
      stage.addEventListener("touchcancel", () => { swipeStart = null; });
      stage.addEventListener("touchend", event => {
        const start = swipeStart;
        swipeStart = null;
        if (!start || event.touches.length || stage.dataset.zoomMode !== "fit") return;
        const end = event.changedTouches[0];
        const dx = end.clientX - start.clientX;
        const dy = end.clientY - start.clientY;
        if (Math.abs(dx) < 48 || Math.abs(dx) < Math.abs(dy) * 1.5) return;
        if (event.cancelable) event.preventDefault();
        stepImage(dx < 0 ? 1 : -1);
      }, { passive: false });
    }

    function openImage({ imgTitle, imgUrl, imgDl, items, index = 0 }) {
      imgModalReturnFocus = document.activeElement;
      gallery = items?.length ? items : [{ title: imgTitle, url: imgUrl, dl: imgDl }];
      openModal("modal-image");
      showImage(index);
      $("img-modal-title").focus({ preventScroll: true });
      document.addEventListener("keydown", onImageKey);
    }

    function closeImage() {
      document.removeEventListener("keydown", onImageKey);
      imgModalController?.reset();
      const trigger = gallery[imageIndex]?.trigger;
      const returnFocus = trigger?.isConnected && trigger.checkVisibility() ? trigger : imgModalReturnFocus;
      gallery = [];
      imageIndex = 0;
      swipeStart = null;
      imgModalReturnFocus = null;
      if (returnFocus?.checkVisibility?.()) returnFocus.focus({ preventScroll: true });
    }

    function closeFile() {
      // Unload embedded previews and invalidate requests for the closed file.
      fpState?.imageController?.destroy();
      fpState?.disposeModel?.();
      releaseDocxPreview(fpState);
      const returnFocus = fpState?.returnFocus;
      fpState = null;
      if (returnFocus?.checkVisibility?.()) returnFocus.focus({ preventScroll: true });
      const body = $("fp-body");
      body.classList.remove("is-image-preview");
      body.querySelectorAll("video").forEach((video) => {
        video.pause();
        video.removeAttribute("src");
        video.load();
      });
      body.replaceChildren();
    }

    function closePicker() {
      clearTimeout(filePicker?.timer);
      for (const btn of getFileTriggers()) btn.classList.remove("is-active");
      const returnFocus = filePicker?.returnFocus;
      filePicker = null;
      if (returnFocus && (!returnFocus.checkVisibility || returnFocus.checkVisibility())) returnFocus.focus();
    }

    function syncImages() {
      fpState?.imageController?.sync();
      imgModalController?.sync();
    }

    function wireEvents() {
      imgModalController = bindImagePreviewStage($("img-modal-stage"));
      bindGallery($("img-modal-stage"));
      $("fp-copy-path").addEventListener("click", () => {
        const path = fpState?.path;
        if (!path) return;
        navigator.clipboard?.writeText(path).then(() => toast(tr("action.copiedPath", { path })));
      });
      $("fp-copy-text").addEventListener("click", () => {
        if (!fpState) return;
        const text = fpState.editing ? fpState.draft : fpState.contentText;
        navigator.clipboard?.writeText(text).then(() => toast(tr("action.copied")));
      });
      $("fp-edit-btn").addEventListener("click", beginFileEdit);
      $("fp-save-btn").addEventListener("click", () => saveFilePreview());
      $("fp-cancel-edit-btn").addEventListener("click", cancelFileEdit);
      $("fp-reload-btn").addEventListener("click", reloadFilePreview);
      $("fp-overwrite-btn").addEventListener("click", () => saveFilePreview(true));
      $("fp-toggle-md").addEventListener("click", () => {
        if (fpState.editing) {
          fpState.selection = getFileEditorSelection();
          fpState.editPreview = !fpState.editPreview;
        } else {
          fpState.showRawMd = !fpState.showRawMd;
        }
        renderFilePreviewBody();
        if (fpState.editing && !fpState.editPreview) focusFileEditor(fpState.selection);
      });

      $("btn-open-file-workspace").addEventListener("click", () => navigateOpenFileDirectory(filePicker.workspace));
      $("modal-open-file").querySelectorAll("[data-open-directory]").forEach((button) => {
        button.addEventListener("click", () => navigateOpenFileDirectory(button.dataset.openDirectory));
      });
      const fileInput = $("open-file-input");
      const openTypedFile = () => {
        const path = fileInput.value.trim();
        if (path.endsWith("/") || ["~", ".", ".."].includes(path)) navigateOpenFileDirectory(path);
        else openPickedFile(path);
      };
      fileInput.addEventListener("input", () => updateOpenFilePath());
      fileInput.addEventListener("keydown", (event) => {
        if (event.key !== "Enter" || event.isComposing) return;
        event.preventDefault();
        openTypedFile();
      });
      $("btn-open-file-go").addEventListener("click", openTypedFile);
      $("btn-open-file-create").addEventListener("click", () => openPickedFile(fileInput.value.trim(), true));
      $("open-file-list").addEventListener("click", (event) => {
        const row = event.target.closest(".open-file-entry");
        if (row?.dataset.directory) navigateOpenFileDirectory(row.dataset.directory);
        else if (row?.dataset.file) openPickedFile(row.dataset.file, false, true);
      });
    }

    return {
      openFile: openFilePreview, openPicker: openQuickFilePicker, openImage, openAttachment: openAttachmentPreview, canPreviewAttachment,
      closeFile, closePicker, closeImage, syncImages, wireEvents, fileRoute,
      get isOpen() { return Boolean(fpState || filePicker); },
      get isEditing() { return Boolean(fpState?.editing); },
      isFileDirty, canDiscardFileDraft, saveFile: saveFilePreview, getActiveImagePreviewController,
    };
  };
})();
