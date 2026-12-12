import {
  API, escHtml, tr, ALERT_TRIANGLE_SVG, DOC_PREVIEW_EXT, DOC_PREVIEW_LINE_ANCHOR, DOC_PREVIEW_MAX_CARDS,
  DOC_PREVIEW_CACHE_MAX, DOC_PREVIEW_FALLBACK_TTL_MS, docPreviewCache,
} from "./state.js";
import { workspaceBasename } from "./format.js";
import { callbacks } from "./callbacks.js";


  function parseMarkdownDocRef(rawPath, label = "", literal = false) {
    const raw = String(rawPath || "").trim();
    if (!raw || /^https?:\/\//i.test(raw)) return null;
    const isFileURI = raw.startsWith("file://");
    let fetchPath = raw;
    if (!literal && DOC_PREVIEW_LINE_ANCHOR.test(raw)) {
      fetchPath = raw.replace(DOC_PREVIEW_LINE_ANCHOR, "");
    }
    let decoded = isFileURI ? fetchPath.slice("file://".length) : fetchPath;
    if (isFileURI) {
      try {
        decoded = decodeURIComponent(decoded);
      } catch {
        // Keep raw filesystem path when it contains a literal percent sign.
      }
    }
    const filename = workspaceBasename(decoded);
    if (!filename || !DOC_PREVIEW_EXT.test(filename)) return null;
    const dedupKey = decoded.startsWith("/")
      ? "abs:" + decoded
      : "rel:" + decoded.replace(/^(?:\.\/)+/, "");
    return {
      rawPath: raw,
      fetchPath,
      dedupKey,
      filename,
      label: String(label || filename).trim() || filename,
      literal: Boolean(literal),
    };
  }

  function formatDocPreviewSnippet(rawText) {
    const sample = String(rawText ?? "").slice(0, 2048).replace(/\r\n?/g, "\n");
    const stripped = sample.replace(/^---\n[\s\S]*?\n---(?:\n|$)/, "");
    const cleanInline = (line) => line
      .replace(/!\[([^\]]*)\]\([^)]*\)/g, "$1")
      .replace(/\[([^\]]+)\]\([^)]*\)/g, "$1")
      .replace(/`([^`]+)`/g, "$1")
      .replace(/\*\*([^*]+)\*\*/g, "$1")
      .replace(/__([^_]+)__/g, "$1")
      .replace(/(^|[^\w*])\*([^*]+)\*/g, "$1$2")
      .replace(/(^|[^\w_])_([^_]+)_/g, "$1$2")
      .replace(/\s+/g, " ")
      .trim();

    let heading = "";
    const excerptLines = [];
    for (const rawLine of stripped.split("\n")) {
      const trimmed = rawLine.trim();
      if (!trimmed) continue;
      if (/^(?:`{3,}|~{3,})/.test(trimmed)) continue;
      if (/^([-*_])(?:[ \t]*\1){2,}$/.test(trimmed)) continue;
      if (/^\|?[\s:-]+\|[\s|:-]+$/.test(trimmed)) continue;
      const headingMatch = trimmed.match(/^#{1,6}\s+(.+)$/);
      if (headingMatch) {
        const cleanHeading = cleanInline(headingMatch[1]);
        if (!cleanHeading) continue;
        if (!heading && excerptLines.length === 0) {
          heading = cleanHeading.slice(0, 88);
          continue;
        }
        excerptLines.push(cleanHeading.slice(0, 120));
      } else {
        const normalized = trimmed
          .replace(/^>\s*/, "")
          .replace(/^[-*+]\s+(?:\[[ xX]\]\s*)?/, "")
          .replace(/^\d+\.\s+/, "")
          .replace(/^\|\s*|\s*\|$/g, "")
          .replace(/\s*\|\s*/g, " · ");
        const clean = cleanInline(normalized);
        if (clean) excerptLines.push(clean.slice(0, 120));
      }
      if (excerptLines.length >= 4) break;
    }
    return {
      heading,
      excerpt: excerptLines.join("\n"),
      empty: !heading && excerptLines.length === 0,
    };
  }

  function collectMarkdownDocRefs(root, maxCards = DOC_PREVIEW_MAX_CARDS) {
    if (!root) return [];
    const seen = new Set();
    const refs = [];
    for (const el of root.querySelectorAll(".local-file-ref")) {
      if (el.closest("code, pre")) continue;
      const literal = Boolean(el.dataset.filePath);
      const path = el.dataset.filePath || el.dataset.previewPath || el.dataset.copyPath;
      const parsed = parseMarkdownDocRef(path, el.textContent, literal);
      if (!parsed || seen.has(parsed.dedupKey)) continue;
      seen.add(parsed.dedupKey);
      refs.push(parsed);
      if (refs.length >= maxCards) break;
    }
    return refs;
  }

  function docPreviewCacheKey(projectId, threadId, fetchPath) {
    return `${projectId || ""}\0${threadId || ""}\0${fetchPath || ""}`;
  }

  function setDocPreviewCache(key, value) {
    if (docPreviewCache.has(key)) docPreviewCache.delete(key);
    docPreviewCache.set(key, value);
    if (docPreviewCache.size > DOC_PREVIEW_CACHE_MAX) {
      const oldest = docPreviewCache.keys().next().value;
      if (oldest !== undefined) docPreviewCache.delete(oldest);
    }
  }

  function invalidateDocPreviewCache(projectId, filePath) {
    if (!projectId) return;
    const prefix = `${projectId}\0`;
    const base = filePath ? workspaceBasename(filePath) : "";
    for (const key of Array.from(docPreviewCache.keys())) {
      if (!key.startsWith(prefix)) continue;
      if (!base || key.endsWith("/" + base) || key.endsWith(":" + base) || (filePath && key.includes(filePath))) {
        docPreviewCache.delete(key);
      }
    }
    if (typeof document === "undefined") return;
    document.querySelectorAll(".md-doc-card").forEach((card) => {
      if (card.dataset.docProjectId !== projectId) return;
      const docKey = card.dataset.docDedupKey || "";
      if (!base || docKey.endsWith("/" + base) || docKey.endsWith(":" + base) || (filePath && docKey.includes(filePath))) {
        const ref = parseMarkdownDocRef(card.dataset.docPath, card.dataset.docName, card.dataset.docLiteral === "1");
        if (ref) {
          card.dataset.state = "loading";
          loadDocPreviewCard(card, ref, { projectId, threadId: card.dataset.docThreadId || "" });
        }
      }
    });
  }

  async function readPreviewText(res, maxBytes = 4096) {
    if (!res.body?.getReader) return (await res.text()).slice(0, maxBytes);
    const reader = res.body.getReader();
    const decoder = new TextDecoder("utf-8");
    let text = "";
    let total = 0;
    try {
      while (total < maxBytes) {
        const { value, done } = await reader.read();
        if (done) break;
        total += value.byteLength;
        text += decoder.decode(value, { stream: true });
        if (total >= maxBytes) {
          void reader.cancel().catch(() => {});
          break;
        }
      }
      text += decoder.decode();
    } finally {
      reader.releaseLock();
    }
    return text;
  }

  function applyDocPreviewContent(card, entry) {
    const headingEl = card.querySelector(".md-doc-card-heading");
    const excerptEl = card.querySelector(".md-doc-card-excerpt");
    if (!headingEl || !excerptEl) return;
    if (entry.status === "ready") {
      headingEl.textContent = entry.heading || "";
      if (entry.empty) {
        excerptEl.textContent = tr("docCard.empty");
        excerptEl.classList.add("is-muted");
      } else {
        excerptEl.textContent = entry.excerpt || "";
        excerptEl.classList.remove("is-muted");
      }
      card.dataset.state = "ready";
      return;
    }
    headingEl.textContent = "";
    excerptEl.textContent = tr("docCard.unavailable");
    excerptEl.classList.add("is-muted");
    card.dataset.state = "fallback";
  }

  function loadDocPreviewCard(card, ref, context) {
    const projectId = context.projectId;
    const threadId = context.threadId || "";
    if (!projectId) {
      applyDocPreviewContent(card, { status: "fallback" });
      return;
    }
    const key = docPreviewCacheKey(projectId, threadId, ref.dedupKey);
    const cached = docPreviewCache.get(key);
    const expiredFallback = cached?.status === "fallback" && cached.expiresAt && Date.now() >= cached.expiresAt;
    if (cached && cached.status !== "loading" && !expiredFallback) {
      applyDocPreviewContent(card, cached);
      return;
    }
    if (expiredFallback) docPreviewCache.delete(key);
    const cardRef = typeof WeakRef === "function" ? new WeakRef(card) : null;
    const applyIfConnected = (result) => {
      const target = cardRef ? cardRef.deref() : card;
      if (target?.isConnected) applyDocPreviewContent(target, result);
    };
    if (cached?.status === "loading" && cached.promise) {
      cached.promise.then(applyIfConnected);
      return;
    }
    const params = { path: ref.fetchPath };
    if (threadId) params.thread_id = threadId;
    if (ref.literal) params.literal = "1";
    const rawUrl = API(callbacks.preview.fileRoute(projectId, "raw", params));
    const loadingEntry = { status: "loading", promise: null };
    const promise = fetch(rawUrl, { credentials: "same-origin" })
      .then(async (res) => {
        if (!res.ok) return { status: "fallback", expiresAt: Date.now() + DOC_PREVIEW_FALLBACK_TTL_MS };
        const text = await readPreviewText(res, 4096);
        return { status: "ready", ...formatDocPreviewSnippet(text) };
      })
      .catch(() => ({ status: "fallback", expiresAt: Date.now() + DOC_PREVIEW_FALLBACK_TTL_MS }))
      .then((result) => {
        if (docPreviewCache.get(key) === loadingEntry) {
          setDocPreviewCache(key, result);
        }
        return result;
      });
    loadingEntry.promise = promise;
    setDocPreviewCache(key, loadingEntry);
    promise.then(applyIfConnected);
  }

  function buildDocPreviewStrip(refs, context) {
    const strip = document.createElement("div");
    strip.className = "md-doc-card-strip";
    for (const ref of refs) {
      const card = document.createElement("button");
      card.type = "button";
      card.className = "md-doc-card";
      card.dataset.state = "loading";
      card.dataset.docPath = ref.rawPath;
      card.dataset.docDedupKey = ref.dedupKey;
      card.dataset.docName = ref.filename;
      card.dataset.docLiteral = ref.literal ? "1" : "0";
      card.dataset.docProjectId = context.projectId || "";
      card.dataset.docThreadId = context.threadId || "";
      card.title = ref.rawPath;
      card.setAttribute("aria-label", tr("docCard.openAria", { name: ref.filename }));
      card.innerHTML = `
        <span class="md-doc-card-preview" aria-hidden="true">
          <span class="md-doc-card-skeleton"><span></span><span></span><span></span></span>
          <span class="md-doc-card-heading"></span>
          <span class="md-doc-card-excerpt"></span>
        </span>
        <span class="md-doc-card-footer">
          <span class="md-doc-card-badge">${escHtml(tr("docCard.badge"))}</span>
          <span class="md-doc-card-name">${escHtml(ref.filename)}</span>
        </span>
      `;
      card.addEventListener("click", () => {
        callbacks.preview.openFile(ref.rawPath, ref.filename, {
          projectId: context.projectId,
          threadId: context.threadId,
          literal: ref.literal,
          returnFocus: card,
        });
      });
      strip.appendChild(card);
      loadDocPreviewCard(card, ref, context);
    }
    return strip;
  }

  function classifySystemAlert(message) {
    if (!message || (message.role !== "assistant" && message.role !== "system")) return null;
    if (message.status === "streaming") return null;
    const raw = String(message.content || "").trim();
    if (!raw) return null;

    const isErrorStatus = message.status === "error";
    let leadMarkdown = "";
    let alertSegment = raw;
    let alertText = raw;
    let hasErrorPrefix = false;
    const appendedErr = isErrorStatus ? raw.match(/^([\s\S]+)\n{2,}\*\*Error:\*\*\s*([\s\S]+)$/) : null;
    if (appendedErr) {
      leadMarkdown = appendedErr[1].trim();
      alertSegment = appendedErr[2].trim();
      alertText = alertSegment;
      hasErrorPrefix = true;
    } else if (/^\*\*Error:\*\*\s*/i.test(raw)) {
      alertSegment = raw.replace(/^\*\*Error:\*\*\s*/i, "").trim();
      alertText = alertSegment;
      hasErrorPrefix = true;
    } else if (/^(?:Error:|Fatal:|CLI error:|Auth(?:entication)? error:|API Error\b|HTTP\s*(?:401|402|403|429)\b)/i.test(raw)) {
      alertSegment = raw;
      alertText = raw.replace(/^(?:Error:|Fatal:|CLI error:)\s*/i, "").trim();
      hasErrorPrefix = true;
    }
    if (!alertText) return null;

    const nonEmptyLines = alertSegment.split(/\n+/).filter((line) => line.trim());
    const hasRichMarkdown = /(?:^|\n)#{1,6}\s|```|^\|.+\||\]\((?:file:\/\/|\/|\.\.?\/|~\/|thread:\/\/)/m.test(alertSegment);
    const isCompactFailure = alertSegment.length <= 650 && nonEmptyLines.length <= 6 && !hasRichMarkdown;
    const errorContext = isErrorStatus || hasErrorPrefix;

    const quotaPattern = /\b(?:insufficient_quota|quota exceeded|out of quota|in arrears|account[^.\n]{0,30}arrears|billing(?: hard)? limit|credit balance[^.\n]{0,25}(?:low|exhausted|depleted)|payment required|usage limit reached|plan limit reached|402\s+payment)\b/i;
    const rateLimitStrong = /(?:hit|reached|exceeded|error|429|throttl\w*|too many requests)[^.\n]{0,30}rate[\s-]?limit|rate[\s-]?limit(?:ed|s)?\b[^.\n]{0,30}(?:exceeded|reached|hit|error|try again|wait|retry)|\btoo many requests\b|\b(?:http\s*429|429\s+(?:too many requests|rate[\s-]?limit|error)|status(?:\s+code)?\s*:?\s*429)\b|\boverloaded_error\b/i;
    const rateLimitErrorCtx = /\brate[\s-]?limit\b/i;
    const authStrong = /\b(?:auth(?:entication)? failed|auth(?:entication)? error|please sign in again|sign in again|log in again|you are not logged in|not logged in|login required|re-?authenticate|token(?: has)? expired|session(?: has)? expired|oauth[^.\n]{0,30}(?:expired|invalid|revoked|failed)|invalid_grant|authentication_error|credentials? (?:expired|invalid|missing)|401\s+unauthorized)\b|^\s*unauthorized\b|\bunauthorized\s*(?::|error|request|access denied)/i;
    const authApiKey = /(?:invalid|missing|expired|revoked|incorrect|unauthorized|bad|rejected|failed)[^.\n]{0,30}\bapi[\s_-]?key\b|\bapi[\s_-]?key\b[^.\n]{0,30}(?:invalid|missing|expired|revoked|incorrect|unauthorized|not found|not set|rejected|failed)/i;
    const authErrorCtx = /\b(?:unauthorized|forbidden|401|403|api[\s_-]?key|auth(?:entication)?|login|sign in|token)\b/i;

    let kind = "";
    if (quotaPattern.test(alertSegment) && (errorContext || isCompactFailure)) {
      kind = "quota";
    } else if (rateLimitStrong.test(alertSegment) && (errorContext || isCompactFailure)) {
      kind = "rate_limit";
    } else if (
      (authStrong.test(alertSegment) && (errorContext || isCompactFailure)) ||
      (authApiKey.test(alertSegment) && (errorContext || isCompactFailure))
    ) {
      kind = "auth";
    } else if (errorContext && rateLimitErrorCtx.test(alertSegment)) {
      kind = "rate_limit";
    } else if (errorContext && authErrorCtx.test(alertSegment)) {
      kind = "auth";
    } else if (isErrorStatus) {
      kind = "driver";
    } else {
      return null;
    }

    const meta = {
      auth: { tone: "danger", titleKey: "alert.auth.title", hintKey: "alert.auth.hint" },
      quota: { tone: "warning", titleKey: "alert.quota.title", hintKey: "alert.quota.hint" },
      rate_limit: { tone: "warning", titleKey: "alert.rateLimit.title", hintKey: "alert.rateLimit.hint" },
      driver: { tone: "danger", titleKey: "alert.driver.title", hintKey: "alert.driver.hint" },
    }[kind];

    return {
      kind,
      tone: meta.tone,
      titleKey: meta.titleKey,
      hintKey: meta.hintKey,
      detail: alertText,
      leadMarkdown,
    };
  }

  function buildSystemAlertCard(alert) {
    const card = document.createElement("div");
    card.className = `system-alert-card tone-${alert.tone}`;
    card.dataset.alertKind = alert.kind;
    card.setAttribute("role", "alert");
    card.innerHTML = `
      <div class="system-alert-icon-wrap" aria-hidden="true">${ALERT_TRIANGLE_SVG}</div>
      <div class="system-alert-body">
        <div class="system-alert-title">${escHtml(tr(alert.titleKey))}</div>
        <div class="system-alert-detail">${escHtml(alert.detail)}</div>
        <div class="system-alert-hint">${escHtml(tr(alert.hintKey))}</div>
      </div>
    `;
    return card;
  }

export {
  collectMarkdownDocRefs, invalidateDocPreviewCache, buildDocPreviewStrip, classifySystemAlert,
  buildSystemAlertCard,
};
