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

      const isLoaded = () => Boolean(img.complete && img.naturalWidth > 0 && img.naturalHeight > 0);

      const computeFitScale = () => {
        if (!isLoaded()) return 1;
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

        const fitScale = computeFitScale();
        const effectiveScale = mode === "fit" ? fitScale : scale;
        stage.dataset.zoomMode = mode;
        stage.dataset.zoomScale = String(Math.round(effectiveScale * 100) / 100);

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
      const onImgClick = () => toggleClickZoom();
      const onOutClick = () => zoomOut();
      const onInClick = () => zoomIn();
      const onFitClick = () => setFit();
      const onActualClick = () => setActual();

      img.addEventListener("load", onLoad);
      img.addEventListener("error", onError);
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
      const match = String(anchor || "").match(/^#?L([1-9]\d*)(?:-L([1-9]\d*))?$/i);
      if (!match) return null;
      const lines = text.split("\n");
      const first = Math.min(Number(match[1]), lines.length) - 1;
      const last = Math.max(first, Math.min(Number(match[2] || match[1]), lines.length) - 1);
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
      if (info?.line_anchor) meta.push("#" + info.line_anchor);
      $("fp-meta-text").textContent = meta.filter(Boolean).join("  ·  ");
      $("fp-meta").title = path;
      $("fp-title-text").textContent = info?.name || fpState.label || workspaceBasename(path);
      $("fp-outside").classList.toggle("hidden", !info?.outside_workspace);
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

    function renderFilePreviewBody() {
      const body = $("fp-body");
      const { info, editing, editPreview, showRawMd, draft, contentText } = fpState;
      fpState.imageController?.destroy();
      fpState.imageController = null;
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
          : `${trunc}<pre class="doc-viewer" style="max-height:none;flex:1">${escHtml(contentText)}</pre>`;
        if (showRendered) bindMessageActions(body, fpState);
      } else {
        body.innerHTML = `
          <div class="preview-state-box">
            <div>${escHtml(tr("preview.binaryHint"))}</div>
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
      const projectId = context.projectId || getContext().projectId;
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
      };
      fpState = file;
      renderFilePreviewMeta();
      renderFilePreviewBody();
      openModal("modal-file-preview");
      $("fp-title").focus();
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

    function openImage({ imgTitle, imgUrl, imgDl }) {
      imgModalReturnFocus = document.activeElement;
      const title = imgTitle || tr("image.modalTitle");
      $("img-modal-title").textContent = title;
      const image = $("img-modal-preview");
      image.alt = title;
      imgModalController?.reset();
      image.src = imgUrl;
      $("img-modal-download").href = imgDl;
      $("img-modal-download").download = imgTitle || "image";
      openModal("modal-image");
      $("img-modal-title").focus({ preventScroll: true });
      imgModalController?.sync();
    }

    function closeImage() {
      imgModalController?.reset();
      const returnFocus = imgModalReturnFocus;
      imgModalReturnFocus = null;
      if (returnFocus?.checkVisibility?.()) returnFocus.focus({ preventScroll: true });
    }

    function closeFile() {
      // Unload embedded previews and invalidate requests for the closed file.
      fpState?.imageController?.destroy();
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
      openFile: openFilePreview, openPicker: openQuickFilePicker, openImage,
      closeFile, closePicker, closeImage, syncImages, wireEvents, fileRoute,
      get isOpen() { return Boolean(fpState || filePicker); },
      get isEditing() { return Boolean(fpState?.editing); },
      isFileDirty, canDiscardFileDraft, saveFile: saveFilePreview, getActiveImagePreviewController,
    };
  };
})();
