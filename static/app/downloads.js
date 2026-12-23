import { $, tr, CLOSE_SVG } from "./state.js";
import { toast } from "./markdown.js";


  // -------------------------------------------------------------------------
  // Safe Downloads for iOS Home-Screen Standalone PWA
  // -------------------------------------------------------------------------
  const DOWNLOAD_MIME_BY_EXT = {
    png: "image/png",
    jpg: "image/jpeg",
    jpeg: "image/jpeg",
    gif: "image/gif",
    webp: "image/webp",
    avif: "image/avif",
    bmp: "image/bmp",
    heic: "image/heic",
    heif: "image/heif",
    svg: "image/svg+xml",
    mp4: "video/mp4",
    m4v: "video/mp4",
    mov: "video/quicktime",
    webm: "video/webm",
    ogg: "video/ogg",
    mp3: "audio/mpeg",
    wav: "audio/wav",
    m4a: "audio/mp4",
    pdf: "application/pdf",
    md: "text/markdown",
    markdown: "text/markdown",
    txt: "text/plain",
    csv: "text/csv",
    json: "application/json",
    html: "text/html",
    htm: "text/html",
    xml: "application/xml",
    yaml: "text/yaml",
    yml: "text/yaml",
    zip: "application/zip",
    gz: "application/gzip",
    tar: "application/x-tar",
    doc: "application/msword",
    docx: "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
    xls: "application/vnd.ms-excel",
    xlsx: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
    ppt: "application/vnd.ms-powerpoint",
    pptx: "application/vnd.openxmlformats-officedocument.presentationml.presentation",
  };

  let pendingDownloadToast = null;
  let standaloneDownloadSeq = 0;
  let standalonePwaDownloadsWired = false;

  function currentNavigator(win = window) {
    if (win && typeof win.navigator === "object" && win.navigator) return win.navigator;
    return typeof navigator !== "undefined" ? navigator : null;
  }

  function isStandalonePWA(win = window) {
    const nav = currentNavigator(win);
    return Boolean(nav?.standalone) || Boolean(win?.matchMedia?.("(display-mode: standalone)")?.matches);
  }

  function isIOSDevice(win = window) {
    const nav = currentNavigator(win);
    if (!nav) return false;
    const ua = String(nav.userAgent || "");
    const platform = String(nav.platform || "");
    const touchPoints = Number(nav.maxTouchPoints || 0);
    return /iPad|iPhone|iPod/.test(ua) || (platform === "MacIntel" && touchPoints > 1);
  }

  function isIOSStandalonePWA(win = window) {
    return isStandalonePWA(win) && isIOSDevice(win);
  }

  function sanitizeDownloadFilename(name) {
    const text = String(name ?? "").replace(/[\x00-\x1f\x7f]/g, "").trim();
    if (!text) return "";
    const parts = text.split(/[\\/]/).filter(Boolean);
    const leaf = parts.length ? parts[parts.length - 1] : text;
    if (leaf === "." || leaf === "..") return "";
    return leaf;
  }

  function parseContentDispositionFilename(header) {
    if (!header || typeof header !== "string") return "";
    const extMatch = header.match(/filename\*\s*=\s*(?:[^'\s;]*'[^'\s;]*')([^;\r\n]+)/i);
    if (extMatch && extMatch[1]) {
      const raw = extMatch[1].trim().replace(/^"(.*)"$/, "$1");
      try {
        const clean = sanitizeDownloadFilename(decodeURIComponent(raw));
        if (clean) return clean;
      } catch {
        const clean = sanitizeDownloadFilename(raw);
        if (clean) return clean;
      }
    }
    const quotedMatch = header.match(/filename\s*=\s*"((?:\\.|[^"\\])+)"/i);
    if (quotedMatch && quotedMatch[1]) {
      const clean = sanitizeDownloadFilename(quotedMatch[1].replace(/\\(.)/g, "$1"));
      if (clean) return clean;
    }
    const plainMatch = header.match(/filename\s*=\s*([^;\r\n]+)/i);
    if (plainMatch && plainMatch[1]) {
      const clean = sanitizeDownloadFilename(plainMatch[1].trim());
      if (clean) return clean;
    }
    return "";
  }

  function filenameFromUrl(url, win = window) {
    if (!url) return "";
    try {
      const base = win?.location?.href || "http://localhost/";
      const parsed = new URL(url, base);
      const pathParam = parsed.searchParams.get("path");
      if (pathParam) {
        const cleanParam = sanitizeDownloadFilename(pathParam);
        if (cleanParam) return cleanParam;
      }
      const seg = parsed.pathname.split("/").filter(Boolean).pop() || "";
      if (!seg || seg === "download" || seg === "export" || seg === "raw") return "";
      try {
        return sanitizeDownloadFilename(decodeURIComponent(seg));
      } catch {
        return sanitizeDownloadFilename(seg);
      }
    } catch {
      return "";
    }
  }

  function inferDownloadMimeType(filename, headerMime = "", blobType = "") {
    const normalize = (value) => String(value || "").split(";")[0].trim().toLowerCase();
    const fromHeader = normalize(headerMime);
    const fromBlob = normalize(blobType);
    const specific = (fromHeader && fromHeader !== "application/octet-stream")
      ? fromHeader
      : (fromBlob && fromBlob !== "application/octet-stream" ? fromBlob : "");
    if (specific) return specific;
    const match = String(filename || "").toLowerCase().match(/\.([a-z0-9]{1,10})$/);
    if (match && DOWNLOAD_MIME_BY_EXT[match[1]]) return DOWNLOAD_MIME_BY_EXT[match[1]];
    return fromHeader || fromBlob || "application/octet-stream";
  }

  function isDownloadAnchor(anchor, win = window) {
    if (!anchor || String(anchor.tagName || "").toLowerCase() !== "a") return false;
    const rawHref = anchor.getAttribute?.("href") ?? anchor.href ?? "";
    if (!rawHref || rawHref.startsWith("#") || /^\s*javascript:/i.test(rawHref)) return false;
    if (anchor.hasAttribute?.("download") || anchor.classList?.contains?.("download-btn")) return true;
    try {
      const base = win?.location?.href || "http://localhost/";
      const resolved = new URL(anchor.href || rawHref, base);
      const origin = win?.location?.origin;
      if (origin && resolved.origin !== origin) return false;
      if (resolved.searchParams.get("download") === "1") return true;
      if (/\/api\/projects\/[^/]+\/library\/[^/]+\/download$/.test(resolved.pathname) && resolved.searchParams.get("inline") !== "1") {
        return true;
      }
      if (/\/api\/threads\/[^/]+\/export$/.test(resolved.pathname)) return true;
    } catch {
      return false;
    }
    return false;
  }

  function openSafeFallbackUrl(url, win = window) {
    if (!url) return false;
    if (typeof win?.open === "function") {
      win.open(url, "_blank", "noopener,noreferrer");
      return true;
    }
    const link = document.createElement("a");
    link.href = url;
    link.target = "_blank";
    link.rel = "noopener noreferrer";
    if (link.style) link.style.display = "none";
    document.body?.appendChild?.(link);
    link.click?.();
    link.remove?.();
    return true;
  }

  function openSafeBlobFallback(blob, win = window) {
    const UrlApi = win?.URL || (typeof URL !== "undefined" ? URL : null);
    if (!blob || typeof UrlApi?.createObjectURL !== "function") return false;
    const objUrl = UrlApi.createObjectURL(blob);
    openSafeFallbackUrl(objUrl, win);
    if (typeof UrlApi.revokeObjectURL === "function") {
      setTimeout(() => {
        try { UrlApi.revokeObjectURL(objUrl); } catch {}
      }, 60000);
    }
    return true;
  }

  function setDownloadTriggerBusy(trigger, busy, token) {
    if (!trigger) return;
    if (busy) {
      if (trigger.dataset) {
        trigger.dataset.downloading = "1";
        trigger.dataset.downloadToken = token;
      }
      trigger.classList?.add("is-downloading");
      trigger.setAttribute?.("aria-busy", "true");
      trigger.setAttribute?.("aria-disabled", "true");
      return;
    }
    if (trigger.dataset?.downloadToken && trigger.dataset.downloadToken !== token) return;
    if (trigger.dataset) {
      delete trigger.dataset.downloading;
      delete trigger.dataset.downloadToken;
    }
    trigger.classList?.remove("is-downloading");
    trigger.removeAttribute?.("aria-busy");
    trigger.removeAttribute?.("aria-disabled");
  }

  function dismissPendingDownloadToast() {
    const active = pendingDownloadToast;
    pendingDownloadToast = null;
    active?.dismiss?.();
  }

  function showDownloadReadyToast({ file, url = "", nav = currentNavigator(), win = window }) {
    dismissPendingDownloadToast();
    const container = $("toast-container");
    if (!container || !file) return null;

    let pendingFile = file;
    let dismissed = false;

    const el = document.createElement("div");
    el.className = "toast toast-interactive toast-download-ready";
    el.setAttribute?.("role", "alert");

    const text = document.createElement("span");
    text.className = "toast-download-text";
    text.textContent = tr("download.readyToSave", { name: file.name });

    const actions = document.createElement("div");
    actions.className = "toast-download-actions";

    const actionBtn = document.createElement("button");
    actionBtn.type = "button";
    actionBtn.className = "toast-action-btn";
    actionBtn.textContent = tr("download.saveOrShare");

    const dismissBtn = document.createElement("button");
    dismissBtn.type = "button";
    dismissBtn.className = "toast-dismiss-btn";
    const closeLabel = tr("action.close");
    dismissBtn.title = closeLabel;
    dismissBtn.setAttribute?.("aria-label", closeLabel);
    dismissBtn.innerHTML = CLOSE_SVG;

    const dismiss = () => {
      if (dismissed) return;
      dismissed = true;
      pendingFile = null;
      if (pendingDownloadToast?.el === el) pendingDownloadToast = null;
      el.remove?.();
    };

    actionBtn.addEventListener("click", () => {
      const readyFile = pendingFile;
      if (!readyFile || actionBtn.disabled) return;
      actionBtn.disabled = true;
      let sharePromise;
      try {
        sharePromise = nav.share({ files: [readyFile], title: readyFile.name });
      } catch (err) {
        sharePromise = Promise.reject(err);
      }
      Promise.resolve(sharePromise).then(
        () => dismiss(),
        (err) => {
          dismiss();
          if (err?.name === "AbortError") return;
          if (url) {
            openSafeFallbackUrl(url, win);
          } else {
            toast(tr("download.failed", { msg: err?.message || String(err) }));
          }
        }
      );
    });

    dismissBtn.addEventListener("click", dismiss);

    actions.appendChild(actionBtn);
    actions.appendChild(dismissBtn);
    el.appendChild(text);
    el.appendChild(actions);
    container.appendChild(el);

    pendingDownloadToast = { el, actionBtn, dismissBtn, dismiss, hasFile: () => Boolean(pendingFile) };
    return pendingDownloadToast;
  }

  async function downloadInStandalonePwa({
    url = "",
    filename = "",
    blob = null,
    mimeType = "",
    trigger = null,
    win = window,
  } = {}) {
    if (trigger?.dataset?.downloading === "1") return { status: "busy" };

    const nav = currentNavigator(win);
    const FileCtor = win?.File || (typeof File !== "undefined" ? File : null);
    const hasShareApi = typeof nav?.share === "function"
      && typeof nav?.canShare === "function"
      && typeof FileCtor === "function";

    if (!hasShareApi) {
      if (url) {
        openSafeFallbackUrl(url, win);
        return { status: "fallback", method: "blank" };
      }
      if (blob) {
        openSafeBlobFallback(blob, win);
        return { status: "fallback", method: "blob-blank" };
      }
      return { status: "noop" };
    }

    const token = String(++standaloneDownloadSeq);
    setDownloadTriggerBusy(trigger, true, token);
    try {
      let payloadBlob = blob;
      let resolvedFilename = sanitizeDownloadFilename(filename);
      let resolvedMime = "";

      if (payloadBlob) {
        resolvedFilename = resolvedFilename || "download";
        resolvedMime = inferDownloadMimeType(resolvedFilename, mimeType, payloadBlob.type);
      } else {
        if (!url) return { status: "noop" };
        const fetchFn = typeof win?.fetch === "function" ? win.fetch.bind(win) : fetch;
        const res = await fetchFn(url, { credentials: "same-origin" });
        if (!res || !res.ok) {
          throw new Error(`HTTP ${res?.status || 0}`);
        }
        const cdHeader = res.headers?.get?.("Content-Disposition") || res.headers?.get?.("content-disposition") || "";
        const ctHeader = res.headers?.get?.("Content-Type") || res.headers?.get?.("content-type") || "";
        payloadBlob = await res.blob();
        resolvedFilename = parseContentDispositionFilename(cdHeader)
          || resolvedFilename
          || filenameFromUrl(url, win)
          || "download";
        resolvedMime = inferDownloadMimeType(resolvedFilename, ctHeader, payloadBlob?.type);
      }

      const file = new FileCtor([payloadBlob], resolvedFilename, { type: resolvedMime });
      let canShareFile = false;
      try {
        canShareFile = Boolean(nav.canShare({ files: [file] }));
      } catch {
        canShareFile = false;
      }

      if (!canShareFile) {
        if (url) {
          openSafeFallbackUrl(url, win);
          return { status: "fallback", method: "blank", filename: resolvedFilename, mimeType: resolvedMime };
        }
        openSafeBlobFallback(payloadBlob, win);
        return { status: "fallback", method: "blob-blank", filename: resolvedFilename, mimeType: resolvedMime };
      }

      try {
        await nav.share({ files: [file], title: resolvedFilename });
        dismissPendingDownloadToast();
        return { status: "shared", filename: resolvedFilename, mimeType: resolvedMime };
      } catch (err) {
        if (err?.name === "AbortError") {
          return { status: "aborted", filename: resolvedFilename, mimeType: resolvedMime };
        }
        if (err?.name === "NotAllowedError") {
          showDownloadReadyToast({ file, url, nav, win });
          return { status: "ready", filename: resolvedFilename, mimeType: resolvedMime };
        }
        if (url) {
          openSafeFallbackUrl(url, win);
          return { status: "fallback", method: "blank", filename: resolvedFilename, mimeType: resolvedMime };
        }
        toast(tr("download.failed", { msg: err?.message || String(err) }));
        return { status: "error", error: err };
      }
    } catch (err) {
      toast(tr("download.failed", { msg: err?.message || String(err) }));
      return { status: "error", error: err };
    } finally {
      setDownloadTriggerBusy(trigger, false, token);
    }
  }

  async function triggerSafeDownload(options = {}) {
    const win = options.win || window;
    if (isIOSStandalonePWA(win)) {
      return downloadInStandalonePwa(options);
    }
    const { url = "", blob = null, filename = "" } = options;
    const UrlApi = win?.URL || (typeof URL !== "undefined" ? URL : null);
    let href = url;
    let revokeUrl = "";
    if (!href && blob && typeof UrlApi?.createObjectURL === "function") {
      href = UrlApi.createObjectURL(blob);
      revokeUrl = href;
    }
    if (!href) return { status: "noop" };
    const link = document.createElement("a");
    link.href = href;
    const cleanName = sanitizeDownloadFilename(filename);
    if (cleanName) link.download = cleanName;
    else link.setAttribute?.("download", "");
    if (link.style) link.style.display = "none";
    document.body?.appendChild?.(link);
    link.click?.();
    link.remove?.();
    if (revokeUrl && typeof UrlApi?.revokeObjectURL === "function") {
      setTimeout(() => {
        try { UrlApi.revokeObjectURL(revokeUrl); } catch {}
      }, 1000);
    }
    return { status: "native", filename: cleanName };
  }

  function handleStandalonePwaDownloadClick(event, win = window) {
    if (!event || event.defaultPrevented) return false;
    if (!isIOSStandalonePWA(win)) return false;
    if (event.button && event.button !== 0) return false;
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return false;
    const target = event.target;
    const targetEl = target?.closest ? target : target?.parentElement;
    const anchor = targetEl?.closest
      ? targetEl.closest("a")
      : (String(target?.tagName || "").toLowerCase() === "a" ? target : null);
    if (!isDownloadAnchor(anchor, win)) return false;
    event.preventDefault();
    if (anchor.dataset?.downloading === "1") return true;
    const url = anchor.href || anchor.getAttribute?.("href") || "";
    const filename = anchor.getAttribute?.("download") || anchor.download || "";
    void downloadInStandalonePwa({ url, filename, trigger: anchor, win });
    return true;
  }

  function wireStandalonePwaDownloads() {
    if (standalonePwaDownloadsWired) return;
    standalonePwaDownloadsWired = true;
    document.addEventListener("click", (event) => handleStandalonePwaDownloadClick(event), true);
  }

export {
  triggerSafeDownload,
  wireStandalonePwaDownloads,
};
