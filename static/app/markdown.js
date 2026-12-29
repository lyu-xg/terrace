import {
  API, state, $, escHtml, i18n, tr, DOWNLOAD_SVG, THREAD_ID, THREAD_LINK_TARGET, MARKDOWN_LABEL_CHAR,
  MARKDOWN_IMAGE_TARGET, IMAGE_EXT, VIDEO_EXT, MARKDOWN_CACHE_MAX, MARKDOWN_CACHE_MAX_CHARS,
  markdownHtmlCache, threadLookupSigCache,
} from "./state.js";
import { statusLabel, threadIndicatorStatus, threadStatusDot, displayThreadTitle } from "./thread-status.js";
import { workspaceBasename } from "./projects.js";
import { hashText } from "./timeline.js";


  // -------------------------------------------------------------------------
  // Utilities & Safe Markdown Renderer
  // -------------------------------------------------------------------------
  function downloadLink(href, filename) {
    const label = escHtml(tr("action.downloadNamed", { name: filename }));
    return `<a class="icon-btn download-btn" href="${escHtml(href)}" download="${escPathAttribute(filename)}" data-i18n-title="action.downloadNamed" data-i18n-aria="action.downloadNamed" title="${label}" aria-label="${label}">${DOWNLOAD_SVG}</a>`;
  }

  function escPathAttribute(path) {
    // HTML parsing normalizes literal carriage returns, which are valid in filenames.
    return escHtml(path).replace(/\r/g, "&#13;");
  }

  function unescapeLinkLabel(label) {
    return label.replace(/\\([\\[\]])/g, "$1");
  }

  function getThreadLookup() {
    return new Map(state.threads.map((thread) => [thread.id, thread]));
  }

  function threadRefInfo(threadId, threadLookup, caption) {
    const thread = threadLookup?.get(threadId);
    const status = threadIndicatorStatus(thread);
    const label = displayThreadTitle(thread) || threadId;
    const missing = Boolean(threadLookup?.size && !thread);
    const title = missing
      ? tr("thread.notFoundToast")
      : tr("thread.jumpTitle", { title: label, status: statusLabel(status, thread?.role) });
    return { status, role: thread?.role, label, missing, title: caption && caption !== label ? `${title}\n${caption}` : title };
  }

  function renderMarkdownMedia(label, target, context) {
    const { projectId = state.activeProjectId, threadId = state.activeThreadId } = context || {};
    const alt = unescapeLinkLabel(label);
    const trimmed = target.trim();
    const destination = trimmed.match(/^(<[^<>]*>|\S+)[ \t]+(?:"[^"]*"|'[^']*'|\([^()]*\))$/)?.[1] ?? trimmed;
    const path = destination.startsWith("<") && destination.endsWith(">")
      ? destination.slice(1, -1)
      : destination.replace(/\\([()])/g, "$1");
    if (/^https?:\/\/\S+$/i.test(path)) {
      return `<a href="${escHtml(path)}" target="_blank" rel="noopener noreferrer">${escHtml(alt || path)}</a>`;
    }

    if (projectId === null) return escHtml(alt || path);
    const isFileURI = path.startsWith("file:///");
    const local = isFileURI ? path.slice("file://".length) : path;
    if (!local || /^(?:\/\/|[a-z][a-z\d+.-]*:)|[\\\x00-\x1f\x7f]/i.test(local)) {
      return `![${escHtml(alt)}](${escHtml(target)})`;
    }
    let filenamePath = local;
    if (isFileURI) {
      try {
        filenamePath = decodeURIComponent(local);
      } catch {
        // A raw filesystem path can contain a literal percent sign.
      }
    }
    const name = workspaceBasename(filenamePath);
    const caption = escHtml(alt || name);
    const relative = !local.startsWith("/") && !local.startsWith("~/");
    const filePath = relative && context?.directory ? context.directory + path : path;
    const pathAttr = escPathAttribute(filePath);
    const image = IMAGE_EXT.test(name);
    const video = VIDEO_EXT.test(name);
    if (!projectId || (!image && !video)) {
      return `<span role="button" tabindex="0" class="local-file-ref file-ref-link" data-file-path="${pathAttr}" title="${pathAttr}">${caption}</span>`;
    }

    const thread = threadId ? `&thread_id=${encodeURIComponent(threadId)}` : "";
    const rawUrl = API(`/api/projects/${encodeURIComponent(projectId)}/files/raw?path=${encodeURIComponent(filePath)}${thread}&literal=1`);
    const src = escHtml(rawUrl);
    if (image) {
      return `<span class="md-media-figure"><button type="button" class="md-media-img-btn" data-file-path="${pathAttr}" data-img-url="${src}" data-img-dl="${src}&amp;download=1" data-img-title="${escHtml(name)}" aria-label="${caption}"><img src="${src}" alt="${escHtml(alt)}" loading="lazy"></button><span class="md-media-caption">${caption}</span></span>`;
    }
    return `<span class="md-media-figure md-media-figure-video">
      <video class="md-media-video" controls playsinline preload="metadata" src="${src}" controlslist="nodownload" aria-label="${caption}"></video>
      <span class="md-media-caption"><span class="md-media-label">${caption}</span>
        <button type="button" class="btn btn-ghost btn-sm md-media-action" data-file-path="${pathAttr}">${escHtml(tr("preview.open"))}</button>
        ${downloadLink(`${rawUrl}&download=1`, name)}
      </span>
    </span>`;
  }

  // Stop at surrounding prose, retaining balanced URL components such as a_(b).
  function balancedUrlPrefix(value) {
    const pairs = { "(": ")", "[": "]", "{": "}" };
    const closers = Object.values(pairs);
    const stack = [];
    for (let i = 0; i < value.length; i++) {
      const ch = value[i];
      if (pairs[ch]) stack.push(i);
      else if (closers.includes(ch)) {
        if (pairs[value[stack.at(-1)]] !== ch) return value.slice(0, stack[0] ?? i);
        stack.pop();
      }
    }
    return stack.length ? value.slice(0, stack[0]) : value;
  }

  function renderInline(text, threadLookup, mediaContext) {
    const tokens = [];
    const keep = (html) => "\0" + (tokens.push(html) - 1) + "\0";
    const webLink = (value, inlineCode = false) => {
      const url = escHtml(value);
      const caption = inlineCode ? `<code>${url}</code>` : url;
      return keep(`<a${inlineCode ? ' class="md-code-link"' : ""} href="${url}" target="_blank" rel="noopener noreferrer">${caption}</a>`);
    };
    const emphasis = (value) => value
      .replace(/\*\*\*([^*\n]+)\*\*\*/g, "<strong><em>$1</em></strong>")
      .replace(/\*\*([^*\n]+)\*\*/g, "<strong>$1</strong>")
      .replace(/(^|[^*])\*([^*\n]+)\*/g, "$1<em>$2</em>");
    const renderRef = (threadId, label, ref) => {
      const id = escHtml(threadId);
      const cssClass = ref.missing ? "thread-ref-link is-missing" : "thread-ref-link";
      return `<a href="#thread/${id}" class="${cssClass}" data-jump-thread="${id}" title="${escHtml(ref.title)}">${threadStatusDot(ref.status, ref.role)}<span class="thread-ref-label">${escHtml(label)}</span><span class="thread-ref-arrow" aria-hidden="true">↗</span></a>`;
    };

    // Scan code, media and links together so their contents stay opaque
    // while formatting surrounding text.
    const pattern = new RegExp(
      String.raw`\x60([^\x60\r\n]+)\x60|(\\?)!\[(${MARKDOWN_LABEL_CHAR}*)\]\((${MARKDOWN_IMAGE_TARGET})\)|\[(${MARKDOWN_LABEL_CHAR}+)\]\(([^)\r\n]*)\)`,
      "g"
    );
    const source = String(text ?? "").replace(/\0/g, "\uFFFD");
    const replaceToken = (match, code, escapedBang, alt, mediaTarget, label, target) => {
      if (code !== undefined) {
        const value = code.trim();
        if (/^https?:\/\/[^\s<>`"']+$/i.test(value) && balancedUrlPrefix(value) === value) {
          return webLink(value, true);
        }
        if (THREAD_ID.test(code) && threadLookup?.has(code)) {
          const ref = threadRefInfo(code, threadLookup);
          return keep(renderRef(code, ref.label, ref));
        }
        return keep(`<code>${escHtml(code)}</code>`);
      }
      // External Markdown may link to the web, never to local files, media or threads.
      if (mediaContext?.external && (alt !== undefined || !/^https?:\/\/\S+$/.test(target))) {
        return keep(escHtml(match));
      }
      if (alt !== undefined) {
        return keep(escapedBang ? escHtml(match.slice(1)) : renderMarkdownMedia(alt, mediaTarget, mediaContext));
      }
      const threadId = target.match(THREAD_LINK_TARGET)?.[1];
      const linkLabel = unescapeLinkLabel(label);
      if (threadId && mediaContext?.projectId === null) return keep(escHtml(linkLabel));
      if (threadId) return keep(renderRef(threadId, linkLabel, threadRefInfo(threadId, threadLookup, linkLabel)));

      // Bare workspace model links also resolve relative to a previewed Markdown file.
      const relativeModel = /^[^\s:/][^\s:]*\.(?:glb|stl|3mf|obj)$/i.test(target) && !target.startsWith("~/");
      const url = escHtml(relativeModel && mediaContext?.directory ? mediaContext.directory + target : target);
      const caption = emphasis(escHtml(linkLabel)).replace(/`([^`\n]+)`/g, "<code>$1</code>");
      if (/^https?:\/\/\S+$/.test(target)) {
        return keep(`<a href="${url}" target="_blank" rel="noopener noreferrer">${caption}</a>`);
      }
      if (relativeModel || /^(?:file:\/\/|\/|\.\.?\/|~\/)\S+$/.test(target)) {
        if (mediaContext?.projectId === null) return keep(escHtml(match));
        return keep(`<span role="button" tabindex="0" class="local-file-ref" data-preview-path="${url}" data-copy-path="${url}" title="${url}">${caption}</span>`);
      }
      return keep(`[${caption}](${url})`);
    };
    const math = typeof window !== "undefined" ? window.TerraceMath : globalThis.TerraceMath;
    const out = math
      ? math.scanInline(source, pattern, replaceToken, keep)
      : source.replace(pattern, replaceToken);
    // Kept tokens are NUL-delimited. Never consume them or expose URL stars to emphasis.
    const linked = out.replace(/(?:(?<![\w+./:-])|(?<=__))https?:\/\/[^\s\0<>`"'。，；：！？、（）【】《》“”‘’「」『』—…]+/gi, (match, offset, source) => {
      let url = balancedUrlPrefix(match).replace(/[.,;:!?]+$/, "");
      // Return only a paired closing marker to the surrounding Markdown.
      const marker = source.slice(Math.max(0, offset - 3), offset).match(/(?:\*{1,3}|~~|__)$/)?.[0];
      if (marker && url.endsWith(marker)) url = url.slice(0, -marker.length);
      else if (marker === "__") return match; // Keep the usual word boundary for unpaired underscores.
      if (!/^https?:\/\/.+/i.test(url)) return match;
      return webLink(url) + match.slice(url.length);
    });
    return emphasis(escHtml(linked)).replace(/\0(\d+)\0/g, (_, i) => tokens[i]);
  }

  function parseMarkdownListLine(line) {
    const match = line.match(/^([ \t]*)([-*+]|\d+\.)([ \t]+)(.*)$/);
    if (!match || isMarkdownThematicBreak(line)) return null;
    const [, indent, marker, spacing, rest] = match;
    const ordered = marker.endsWith(".");
    const task = ordered ? null : rest.match(/^\[([ xX])\]([ \t]+|$)(.*)$/);
    const content = task ? task[3] : rest;
    return {
      indent,
      marker,
      spacing,
      kind: ordered ? "number" : task ? "task" : "bullet",
      checked: Boolean(task && task[1] !== " "),
      taskSpacing: task?.[2] || " ",
      content,
      prefixLength: line.length - content.length,
    };
  }

  function isMarkdownThematicBreak(line) {
    return /^ {0,3}([-*_])(?:[ \t]*\1){2,}[ \t]*$/.test(line);
  }

  function renderMarkdownList(lines, start, inline) {
    const math = typeof window !== "undefined" ? window.TerraceMath : globalThis.TerraceMath;
    const stack = [];
    const html = [];
    const closeList = () => html.push(`</li></${stack.pop().tag}>`);
    let index = start;
    for (; index < lines.length; index++) {
      const line = lines[index];
      if (!line.trim()) continue;
      if (isMarkdownThematicBreak(line)) {
        const indent = line.length - line.trimStart().length;
        while (stack.length && stack.at(-1).contentIndent > indent) closeList();
        if (!stack.length) break;
        html.push("<hr />");
        continue;
      }
      const item = parseMarkdownListLine(line);
      if (!item) {
        if (stack.length && math) {
          const lineIndent = line.slice(0, line.length - line.trimStart().length).replace(/\t/g, "    ").length;
          if (lineIndent > stack[0].indent) {
            const mathBlock = math.matchDisplayBlock(lines, index);
            if (mathBlock) {
              while (stack.length > 1 && stack.at(-1).indent >= lineIndent) closeList();
              html.push(math.renderDisplay(mathBlock.tex));
              index = mathBlock.nextIndex - 1;
              continue;
            }
          }
        }
        break;
      }

      const indent = item.indent.replace(/\t/g, "    ").length;
      const tag = item.kind === "number" ? "ol" : "ul";
      let parent = stack.at(-1);
      while (parent && (parent.indent > indent || (parent.indent === indent && parent.tag !== tag))) {
        closeList();
        parent = stack.at(-1);
      }
      if (parent?.indent === indent) {
        html.push("</li>");
      } else {
        const firstNumber = item.marker.slice(0, -1).replace(/^0+(?=\d)/, "");
        const offset = tag === "ol" && firstNumber !== "1" ? ` start="${firstNumber}"` : "";
        html.push(`<${tag}${offset}>`);
        stack.push({ indent, tag });
      }
      stack.at(-1).contentIndent = indent + item.marker.length + item.spacing.replace(/\t/g, "    ").length;

      if (item.kind === "task") {
        html.push(`<li class="md-task-item"><input type="checkbox" disabled${item.checked ? " checked" : ""}>`);
      } else {
        html.push("<li>");
      }
      const itemMath = math?.matchListItemDisplayBlock(item.content, lines, index, indent);
      if (itemMath) {
        html.push(math.renderDisplay(itemMath.tex));
        index = itemMath.lastIndex;
      } else {
        html.push(inline(item.content));
      }
    }
    while (stack.length) closeList();
    return { html: html.join(""), index };
  }

  function splitTableRow(line) {
    const row = line.trim();
    const cells = [];
    let start = 0;
    const cell = (end) => row.slice(start, end).trim().replace(/\\\|/g, "|");
    // Skip complete inline code spans and escaped characters, including paired backslashes.
    for (const match of row.matchAll(/`[^`\n]+`|\\.|\|/g)) {
      if (match[0] !== "|") continue;
      if (match.index !== 0) cells.push(cell(match.index));
      start = match.index + 1;
    }
    if (!start) return null;
    if (start < row.length) cells.push(cell(row.length));
    return cells;
  }

  function parseTableDelimiterRow(line, expectedCols) {
    const cells = splitTableRow(line);
    if (cells?.length !== expectedCols || !cells.every((c) => /^:?-+:?$/.test(c))) return null;
    return cells.map((c) => {
      if (c.startsWith(":")) return c.endsWith(":") ? "center" : "left";
      return c.endsWith(":") ? "right" : "";
    });
  }

  function matchMarkdownTable(lines, index) {
    const delimiter = lines[index + 1];
    if (!delimiter?.includes("|") || !lines[index].includes("|")) return null;
    const headers = splitTableRow(lines[index]);
    if (!headers?.length) return null;
    const alignments = parseTableDelimiterRow(delimiter, headers.length);
    return alignments && { headers, alignments };
  }

  function renderMarkdown(md, threadLookup, mediaContext, options) {
    if (!md) return "";
    const partitionBlocks = Boolean(options?.partitionBlocks);
    const math = typeof window !== "undefined" ? window.TerraceMath : globalThis.TerraceMath;
    const code = typeof window !== "undefined" ? window.TerraceCode : globalThis.TerraceCode;
    const inline = (text) => renderInline(text, threadLookup, mediaContext);
    const text = String(md).replace(/\r\n/g, "\n");
    const blocks = [];
    // Keep accepting backtick fences after a list or quote marker.
    const openingFence = /^ {0,3}(`{3,}|~{3,})([^\n]*)\n|(`{3,})([a-zA-Z0-9_+#-]*)\n/gm;
    let lastIdx = 0;
    let match;
    while ((match = openingFence.exec(text)) !== null) {
      const [, standalone, info, legacyFence, legacyLang] = match;
      const fence = standalone || legacyFence;
      if (fence[0] === "`" && info?.includes("`")) continue;
      if (match.index > lastIdx) {
        blocks.push({ type: "text", body: text.slice(lastIdx, match.index) });
      }
      const lang = legacyLang ?? (info.trim().match(/^[a-zA-Z0-9_+#-]+(?=[ \t]|$)/)?.[0] || "");
      const closingMarker = `${fence[0]}{${fence.length},}`;
      const closingFence = new RegExp(legacyFence ? closingMarker : `^ {0,3}${closingMarker}[ \\t]*(?:\\n|$)`, "gm");
      closingFence.lastIndex = openingFence.lastIndex;
      const close = closingFence.exec(text);
      blocks.push({ type: "code", lang, closed: Boolean(close), body: text.slice(openingFence.lastIndex, close?.index ?? text.length) });
      lastIdx = close ? closingFence.lastIndex : text.length;
      openingFence.lastIndex = lastIdx;
    }
    if (lastIdx < text.length) {
      blocks.push({ type: "text", body: text.slice(lastIdx) });
    }

    const htmlParts = [];
    const headingPattern = /^(#{1,6})\s+(.+)$/;
    const startsBlock = (lines, index) => {
      const line = lines[index];
      return headingPattern.test(line) || line.startsWith(">") ||
        isMarkdownThematicBreak(line) || parseMarkdownListLine(line) ||
        math?.matchDisplayBlock(lines, index) || matchMarkdownTable(lines, index);
    };
    for (const blk of blocks) {
      if (blk.type === "code") {
        if (blk.lang.toLowerCase() === "mermaid") {
          const escaped = escHtml(blk.body);
          const label = (key) => escHtml(tr(key));
          htmlParts.push(`<terrace-mermaid class="md-mermaid"${blk.closed ? ' data-mermaid-closed="1"' : ""}>
            <div class="md-mermaid-tools">
              <strong>${label("mermaid.name")}</strong>
              <button type="button" data-action="toggle" disabled>${label("mermaid.diagram")}</button>
              <button type="button" data-action="zoom" disabled>${label("mermaid.zoom")}</button>
              <button type="button" data-action="copy" title="${label("mermaid.copy")}">${label("action.copy")}</button>
            </div>
            <div class="md-mermaid-error" role="status" hidden></div>
            <pre><code class="lang-mermaid">${escaped}</code></pre>
            <div class="md-mermaid-viewport" role="button" tabindex="0" aria-label="${label("mermaid.zoom")}" hidden></div>
          </terrace-mermaid>`);
          continue;
        }
        const body = code ? code.highlight(blk.body, code.languageFor(blk.lang)) : escHtml(blk.body);
        htmlParts.push(
          `<pre><button class="copy-code-btn" type="button">${escHtml(tr("action.copy"))}</button><code class="lang-${escHtml(
            blk.lang
          )}">${body}</code></pre>`
        );
        continue;
      }
      const lines = blk.body.split("\n");
      let i = 0;
      while (i < lines.length) {
        const ln = lines[i];
        if (!ln.trim()) {
          i++;
          continue;
        }
        // Headings
        const hm = ln.match(headingPattern);
        if (hm) {
          const lvl = hm[1].length;
          htmlParts.push(`<h${lvl}>${inline(hm[2])}</h${lvl}>`);
          i++;
          continue;
        }
        // Blockquote
        if (ln.startsWith(">")) {
          const rawQlines = [];
          while (i < lines.length && lines[i].startsWith(">")) {
            rawQlines.push(lines[i].replace(/^>\s?/, ""));
            i++;
          }
          const qHtml = math
            ? math.renderBlockquoteLines(rawQlines, inline)
            : rawQlines.map((line) => inline(line)).join("<br>");
          htmlParts.push(`<blockquote>${qHtml}</blockquote>`);
          continue;
        }
        // Display math block ($$...$$ or \[...\], single-line or multi-line)
        const mathBlock = math?.matchDisplayBlock(lines, i);
        if (mathBlock) {
          htmlParts.push(math.renderDisplay(mathBlock.tex));
          i = mathBlock.nextIndex;
          continue;
        }
        const table = !parseMarkdownListLine(ln) && matchMarkdownTable(lines, i);
        if (table) {
          const { headers, alignments } = table;
          const renderRow = (cells, tag) => {
            const content = alignments.map((align, column) => {
              const attr = align ? ` class="md-align-${align}"` : "";
              return `<${tag}${attr}>${inline(cells[column] ?? "")}</${tag}>`;
            });
            return `<tr>${content.join("")}</tr>`;
          };
          i += 2;
          const rows = [];
          while (i < lines.length && lines[i].includes("|") && !startsBlock(lines, i)) {
            const cells = splitTableRow(lines[i]);
            if (!cells) break;
            rows.push(renderRow(cells, "td"));
            i++;
          }
          htmlParts.push(
            `<div class="md-table-wrap"><table><thead>${renderRow(headers, "th")}</thead><tbody>${rows.join("")}</tbody></table></div>`
          );
          continue;
        }
        if (isMarkdownThematicBreak(ln)) {
          htmlParts.push("<hr />");
          i++;
          continue;
        }
        if (parseMarkdownListLine(ln)) {
          const list = renderMarkdownList(lines, i, inline);
          htmlParts.push(list.html);
          i = list.index;
          continue;
        }
        // Paragraph
        const plines = [];
        while (i < lines.length && lines[i].trim() && !startsBlock(lines, i)) {
          plines.push(inline(lines[i]));
          i++;
        }
        // Dashes directly beneath paragraph text are a Setext heading underline.
        if (/^ {0,3}-{3,}[ \t]*$/.test(lines[i] || "")) {
          htmlParts.push(`<h2>${plines.join("<br>")}</h2>`);
          i++;
        } else {
          htmlParts.push(`<p>${plines.join("<br>")}</p>`);
        }
      }
    }
    if (!partitionBlocks) return htmlParts.join("");
    let blockIdx = 0;
    return htmlParts
      .map((part) => (part === "<hr />" ? part : `<div class="md-block" data-block-idx="${blockIdx++}">${part}</div>`))
      .join("");
  }

  function threadLookupSignature(threadLookup) {
    if (!threadLookup || !threadLookup.size) return "";
    const cached = threadLookupSigCache.get(threadLookup);
    if (cached !== undefined) return cached;
    const parts = [];
    for (const [id, thread] of threadLookup) {
      parts.push(`${id}:${thread?.role || ""}:${threadIndicatorStatus(thread)}:${displayThreadTitle(thread) || ""}`);
    }
    parts.sort();
    const sig = String(hashText(parts.join("|")));
    threadLookupSigCache.set(threadLookup, sig);
    return sig;
  }

  function renderMessageMarkdown(md, threadLookup, mediaContext, { cacheable = true, partitionBlocks = false } = {}) {
    const text = String(md ?? "");
    if (!text) return "";
    if (!cacheable || text.length > MARKDOWN_CACHE_MAX_CHARS) {
      return renderMarkdown(text, threadLookup, mediaContext, { partitionBlocks });
    }
    const lang = i18n?.getLang() || "";
    const projectId = mediaContext?.projectId === null ? null : mediaContext?.projectId ?? state.activeProjectId ?? "";
    const threadId = mediaContext?.threadId ?? state.activeThreadId ?? "";
    const directory = mediaContext?.directory ?? "";
    const modeFlag = partitionBlocks ? "b" : "p";
    const refSig = text.includes("thr_") ? threadLookupSignature(threadLookup) : "";
    const key = `${lang}\0${projectId}\0${threadId}\0${directory}\0${modeFlag}\0${refSig}\0${text}`;
    const hit = markdownHtmlCache.get(key);
    if (hit !== undefined) {
      markdownHtmlCache.delete(key);
      markdownHtmlCache.set(key, hit);
      return hit;
    }
    const html = renderMarkdown(text, threadLookup, mediaContext, { partitionBlocks });
    if (markdownHtmlCache.size >= MARKDOWN_CACHE_MAX) {
      const oldestKey = markdownHtmlCache.keys().next().value;
      if (oldestKey !== undefined) markdownHtmlCache.delete(oldestKey);
    }
    markdownHtmlCache.set(key, html);
    return html;
  }

  function toast(msg) {
    const el = document.createElement("div");
    el.className = "toast";
    el.textContent = msg;
    const container = $("modal-terrace-settings")?.open ? $("settings-toasts") : $("toast-container");
    container.appendChild(el);
    setTimeout(() => {
      if (!el.isConnected) return;
      if (window.matchMedia?.("(prefers-reduced-motion: reduce)")?.matches) {
        el.remove();
        return;
      }
      el.classList.add("is-leaving");
      const done = () => el.remove();
      el.addEventListener("transitionend", done, { once: true });
      setTimeout(done, 200);
    }, 3300);
  }

export {
  downloadLink, escPathAttribute, unescapeLinkLabel, getThreadLookup, threadRefInfo, parseMarkdownListLine,
  renderMarkdown, renderMessageMarkdown, toast,
};
