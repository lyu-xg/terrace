/* Self-hosted LaTeX math parsing & KaTeX rendering helper for Terrace */
(function (root) {
  "use strict";

  const INLINE_CODE_SPAN_RE = /`[^`\r\n]+`/;
  const ASCII_ALNUM_RE = /[A-Za-z0-9]/;
  const WHITESPACE_RE = /\s/;
  const CLOSE_FOLLOW_BLOCKED_RE = /[A-Za-z0-9$]/;
  const PROTECTED_LINK_TARGET_RE = /^(?:https?:\/\/|file:\/\/|\/|\.\.?\/|~\/|thread:(?:\/\/)?|#thread\/)\S+$/;

  function isProtectedPatternMatch(match) {
    if (!match) return false;
    // Groups from renderInline's pattern: [full, code, escapedBang, alt, mediaTarget, label, target]
    if (match[1] !== undefined) return true; // inline code span
    if (match[3] !== undefined) return true; // image / media
    const target = match[6];
    return typeof target === "string" && PROTECTED_LINK_TARGET_RE.test(target);
  }

  const { escHtml } = typeof module !== "undefined" && module.exports
    ? require("./dom.js")
    : root.TerraceDOM;

  function getKatex() {
    if (root && root.katex && typeof root.katex.renderToString === "function") {
      return root.katex;
    }
    if (typeof globalThis !== "undefined" && globalThis.katex && typeof globalThis.katex.renderToString === "function") {
      return globalThis.katex;
    }
    return null;
  }

  function isEscaped(str, idx) {
    let count = 0;
    for (let i = idx - 1; i >= 0 && str[i] === "\\"; i--) {
      count++;
    }
    return (count & 1) === 1;
  }

  function findUnescaped(str, needle, from) {
    let pos = from;
    while (pos <= str.length - needle.length) {
      const found = str.indexOf(needle, pos);
      if (found === -1) return -1;
      if (!isEscaped(str, found)) return found;
      pos = found + 1;
    }
    return -1;
  }

  function renderTex(tex, displayMode) {
    const source = String(tex ?? "").trim();
    const katex = getKatex();
    if (!katex) {
      return `<code>${escHtml(source)}</code>`;
    }
    return katex.renderToString(source, {
      displayMode: Boolean(displayMode),
      throwOnError: false,
      trust: false,
      strict: "ignore",
    });
  }

  function renderDisplay(tex, options) {
    const source = String(tex ?? "").trim();
    const inline = Boolean(options && options.inline);
    const attr = escHtml(source);
    const rendered = renderTex(source, true);
    if (inline) {
      return `<span class="md-math-block md-math-block-inline" data-tex="${attr}">${rendered}</span>`;
    }
    return `<div class="md-math-block" data-tex="${attr}">${rendered}</div>`;
  }

  function renderInlineMath(tex) {
    const source = String(tex ?? "").trim();
    return `<span class="md-math-inline">${renderTex(source, false)}</span>`;
  }

  function matchDisplayBlock(lines, startIndex) {
    if (!lines || startIndex < 0 || startIndex >= lines.length) return null;
    const trimmed = lines[startIndex].trim();
    const openDelim = trimmed.startsWith("$$")
      ? "$$"
      : trimmed.startsWith("\\[")
        ? "\\["
        : null;
    if (!openDelim) return null;
    const closeDelim = openDelim === "$$" ? "$$" : "\\]";

    const sameLineClose = findUnescaped(trimmed, closeDelim, 2);
    if (sameLineClose !== -1) {
      if (sameLineClose + 2 !== trimmed.length) return null;
      const tex = trimmed.slice(2, sameLineClose).trim();
      return tex ? { tex, nextIndex: startIndex + 1 } : null;
    }

    const parts = [trimmed.slice(2)];
    for (let j = startIndex + 1; j < lines.length; j++) {
      const endTrim = lines[j].trimEnd();
      const closePos = findUnescaped(endTrim, closeDelim, 0);
      if (closePos !== -1) {
        if (closePos + 2 !== endTrim.length) return null;
        parts.push(endTrim.slice(0, closePos));
        const tex = parts.join("\n").trim();
        return tex ? { tex, nextIndex: j + 1 } : null;
      }
      parts.push(lines[j]);
    }
    return null;
  }

  function lineIndentWidth(line) {
    return line.slice(0, line.length - line.trimStart().length).replace(/\t/g, "    ").length;
  }

  function matchListItemDisplayBlock(itemContent, lines, index, itemIndent) {
    const trimmed = String(itemContent ?? "").trim();
    if (!trimmed.startsWith("$$") && !trimmed.startsWith("\\[")) return null;
    const single = matchDisplayBlock([trimmed], 0);
    if (single) {
      return { tex: single.tex, lastIndex: index };
    }
    const openDelim = trimmed.startsWith("$$") ? "$$" : "\\[";
    const closeDelim = openDelim === "$$" ? "$$" : "\\]";
    if (findUnescaped(trimmed, closeDelim, 2) !== -1) return null;

    const minIndent = typeof itemIndent === "number" ? itemIndent : 0;
    const parts = [trimmed.slice(2)];
    for (let j = index + 1; j < lines.length; j++) {
      const line = lines[j];
      if (line.trim() && lineIndentWidth(line) <= minIndent) return null;
      const endTrim = line.trimEnd();
      const closePos = findUnescaped(endTrim, closeDelim, 0);
      if (closePos !== -1) {
        if (closePos + 2 !== endTrim.length) return null;
        parts.push(endTrim.slice(0, closePos));
        const tex = parts.join("\n").trim();
        return tex ? { tex, lastIndex: j } : null;
      }
      parts.push(line);
    }
    return null;
  }

  function renderBlockquoteLines(rawLines, inline) {
    const out = [];
    let textBuf = [];
    const flushText = () => {
      if (!textBuf.length) return;
      out.push(textBuf.map((line) => inline(line)).join("<br>"));
      textBuf = [];
    };
    let i = 0;
    while (i < rawLines.length) {
      const block = matchDisplayBlock(rawLines, i);
      if (block) {
        flushText();
        out.push(renderDisplay(block.tex));
        i = block.nextIndex;
        continue;
      }
      textBuf.push(rawLines[i]);
      i++;
    }
    flushText();
    return out.join("");
  }

  function matchInlineAt(source, idx) {
    const ch = source[idx];
    if (ch === "\\") {
      if (isEscaped(source, idx)) return null;
      const next = source[idx + 1];
      if (next === "$") {
        return { end: idx + 2, html: "$" };
      }
      if (next === "(") {
        const closeIdx = findUnescaped(source, "\\)", idx + 2);
        if (closeIdx === -1) return null;
        const raw = source.slice(idx + 2, closeIdx);
        if (INLINE_CODE_SPAN_RE.test(raw)) return null;
        const tex = raw.trim();
        if (!tex) return null;
        return { end: closeIdx + 2, html: renderInlineMath(tex) };
      }
      if (next === "[") {
        const closeIdx = findUnescaped(source, "\\]", idx + 2);
        if (closeIdx === -1) return null;
        const raw = source.slice(idx + 2, closeIdx);
        if (INLINE_CODE_SPAN_RE.test(raw)) return null;
        const tex = raw.trim();
        if (!tex) return null;
        return { end: closeIdx + 2, html: renderDisplay(tex, { inline: true }) };
      }
      return null;
    }

    if (ch !== "$" || isEscaped(source, idx)) return null;

    if (source[idx + 1] === "$") {
      const closeIdx = findUnescaped(source, "$$", idx + 2);
      if (closeIdx !== -1) {
        const raw = source.slice(idx + 2, closeIdx);
        if (!INLINE_CODE_SPAN_RE.test(raw)) {
          const tex = raw.trim();
          if (tex) {
            return { end: closeIdx + 2, html: renderDisplay(tex, { inline: true }) };
          }
        }
      }
      // Keep unclosed or empty $$ literal without letting the second $ open inline math.
      return { end: idx + 2, skip: true };
    }

    // Standard Pandoc / GitHub inline $...$ rules (plus ASCII-letter guard after closing $
    // so bare URLs like https://x/$a/$b, shell vars $HOME:$PATH, and CJK currency $5，$x$ stay intact):
    // - opening $ not preceded by \ or ASCII [A-Za-z0-9]
    // - no whitespace immediately after opening $
    // - closing $ is the first unescaped $, not preceded by whitespace,
    //   and not followed by ASCII [A-Za-z0-9] or $.
    if (idx > 0 && ASCII_ALNUM_RE.test(source[idx - 1])) return null;
    if (idx + 1 >= source.length || WHITESPACE_RE.test(source[idx + 1])) return null;

    const closeIdx = findUnescaped(source, "$", idx + 1);
    if (closeIdx === -1 || closeIdx <= idx + 1) return null;
    if (WHITESPACE_RE.test(source[closeIdx - 1])) return null;
    if (closeIdx + 1 < source.length && CLOSE_FOLLOW_BLOCKED_RE.test(source[closeIdx + 1])) return null;

    const raw = source.slice(idx + 1, closeIdx);
    if (INLINE_CODE_SPAN_RE.test(raw)) return null;
    const tex = raw.trim();
    if (!tex) return null;
    return { end: closeIdx + 1, html: renderInlineMath(tex) };
  }

  function findNextMathTrigger(source, from) {
    for (let i = from; i < source.length; i++) {
      const ch = source[i];
      if (ch === "$") return i;
      if (ch === "\\") {
        const next = source[i + 1];
        if (next === "$" || next === "(" || next === "[") return i;
      }
    }
    return -1;
  }

  function scanInline(source, pattern, onMatch, keep) {
    if (!source || (source.indexOf("$") === -1 && source.indexOf("\\") === -1)) {
      return source.replace(pattern, onMatch);
    }
    pattern.lastIndex = 0;
    let nextPattern = pattern.exec(source);
    let mathIdx = findNextMathTrigger(source, 0);
    let pos = 0;
    let out = "";

    while (pos < source.length) {
      while (nextPattern && nextPattern.index < pos) {
        pattern.lastIndex = pos;
        nextPattern = pattern.exec(source);
      }
      if (mathIdx !== -1 && mathIdx < pos) {
        mathIdx = findNextMathTrigger(source, pos);
      }
      const patIdx = nextPattern ? nextPattern.index : Infinity;
      const effectiveMathIdx = mathIdx === -1 ? Infinity : mathIdx;

      if (patIdx === Infinity && effectiveMathIdx === Infinity) {
        out += source.slice(pos);
        break;
      }

      if (patIdx <= effectiveMathIdx) {
        out += source.slice(pos, patIdx);
        out += onMatch(...nextPattern);
        pos = patIdx + nextPattern[0].length;
        pattern.lastIndex = pos;
        nextPattern = pattern.exec(source);
      } else {
        const matched = matchInlineAt(source, effectiveMathIdx);
        if (matched && (matched.skip || patIdx >= matched.end || !isProtectedPatternMatch(nextPattern))) {
          out += source.slice(pos, effectiveMathIdx);
          out += matched.skip ? source.slice(effectiveMathIdx, matched.end) : keep(matched.html);
          pos = matched.end;
        } else {
          out += source.slice(pos, effectiveMathIdx + 1);
          pos = effectiveMathIdx + 1;
        }
      }
    }
    return out;
  }

  const api = {
    renderTex,
    renderDisplay,
    renderInlineMath,
    matchDisplayBlock,
    matchListItemDisplayBlock,
    renderBlockquoteLines,
    matchInlineAt,
    scanInline,
  };

  if (typeof module !== "undefined" && module.exports) {
    module.exports = api;
  }
  if (root) {
    root.TerraceMath = api;
  }
})(typeof window !== "undefined" ? window : globalThis);
