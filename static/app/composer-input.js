// Plain-text contenteditable adapter for the chat composer (Coordinator + Worker panes).
// Keeps DOM reading, selection offset mapping, focus restoration, placeholder sync,
// and empty-state normalization consistent across Chromium, Gecko (Firefox/Zen), and WebKit.

const COMPOSER_BLOCK_TAGS = new Set([
  "DIV", "P", "LI", "BLOCKQUOTE", "PRE", "H1", "H2", "H3", "H4", "H5", "H6",
]);

const COMPOSER_IGNORED_TAGS = new Set([
  "STYLE", "SCRIPT", "NOSCRIPT", "TEMPLATE", "META", "LINK", "TITLE",
]);

const COMPOSER_SELECTION_CACHE = new WeakMap();
const COMPOSER_POINTER_FOCUS = new WeakMap();
const COMPOSER_EDIT_DEPTH = new WeakMap();

function normalizeComposerNewlines(text) {
  return String(text ?? "").replace(/\r\n?/g, "\n");
}

function isTextControlElement(el) {
  const tag = String(el?.tagName || "").toUpperCase();
  return tag === "TEXTAREA" || tag === "INPUT";
}

function isBlockElement(node) {
  return Boolean(node && node.nodeType === 1 && COMPOSER_BLOCK_TAGS.has(String(node.tagName || "").toUpperCase()));
}

function isBrElement(node) {
  return Boolean(node && node.nodeType === 1 && String(node.tagName || "").toUpperCase() === "BR");
}

function isTrailingBr(children, index) {
  if (!isBrElement(children[index])) return false;
  for (let i = index + 1; i < children.length; i++) {
    const sibling = children[i];
    if (isBlockElement(sibling)) return true;
    if (sibling.nodeType === 3 && !sibling.data) continue;
    return false;
  }
  return true;
}

function readContentEditableText(root) {
  if (!root) return "";
  const childNodes = root.childNodes;
  if (!childNodes || !childNodes.length) {
    if (typeof root.textContent === "string") return normalizeComposerNewlines(root.textContent);
    if (typeof root.value === "string") return normalizeComposerNewlines(root.value);
    return "";
  }
  let out = "";
  let hasLine = false;
  let prevWasBlock = false;

  const walk = (container) => {
    const children = container.childNodes || [];
    for (let i = 0; i < children.length; i++) {
      const child = children[i];
      if (child.nodeType === 3) {
        const text = normalizeComposerNewlines(child.data);
        if (!text) continue;
        if (prevWasBlock) {
          out += "\n";
          prevWasBlock = false;
        }
        out += text;
        hasLine = true;
      } else if (isBrElement(child)) {
        if (prevWasBlock) {
          out += "\n";
          prevWasBlock = false;
        }
        hasLine = true;
        if (!isTrailingBr(children, i)) out += "\n";
      } else if (isBlockElement(child)) {
        if (hasLine) out += "\n";
        prevWasBlock = false;
        walk(child);
        hasLine = true;
        prevWasBlock = true;
      } else if (child.nodeType === 1) {
        if (COMPOSER_IGNORED_TAGS.has(String(child.tagName || "").toUpperCase())) continue;
        if (prevWasBlock && child.childNodes?.length) {
          out += "\n";
          prevWasBlock = false;
        }
        walk(child);
      }
    }
  };

  walk(root);
  return out;
}

function domPositionToOffset(root, targetNode, targetOffset) {
  if (!root || !targetNode) return null;
  if (typeof root.contains === "function" && targetNode !== root && !root.contains(targetNode)) {
    return null;
  }
  let offset = 0;
  let hasLine = false;
  let prevWasBlock = false;
  let found = null;

  const walk = (container) => {
    const children = container.childNodes || [];
    for (let i = 0; i < children.length; i++) {
      if (container === targetNode && i === targetOffset) {
        found = offset;
        return true;
      }
      const child = children[i];
      if (child.nodeType === 3) {
        const raw = String(child.data || "");
        const text = normalizeComposerNewlines(raw);
        if (text && prevWasBlock) {
          offset += 1;
          prevWasBlock = false;
        }
        if (child === targetNode) {
          const clamped = Math.max(0, Math.min(targetOffset, raw.length));
          found = offset + normalizeComposerNewlines(raw.slice(0, clamped)).length;
          return true;
        }
        if (!text) continue;
        offset += text.length;
        hasLine = true;
      } else if (isBrElement(child)) {
        if (prevWasBlock) {
          offset += 1;
          prevWasBlock = false;
        }
        hasLine = true;
        const trailing = isTrailingBr(children, i);
        if (child === targetNode) {
          found = offset + (!trailing && targetOffset > 0 ? 1 : 0);
          return true;
        }
        if (!trailing) offset += 1;
      } else if (isBlockElement(child)) {
        if (hasLine) offset += 1;
        prevWasBlock = false;
        if (walk(child)) return true;
        hasLine = true;
        prevWasBlock = true;
      } else if (child.nodeType === 1) {
        if (prevWasBlock && child.childNodes?.length) {
          offset += 1;
          prevWasBlock = false;
        }
        if (walk(child)) return true;
      }
    }
    if (container === targetNode && targetOffset >= children.length) {
      found = offset;
      return true;
    }
    return false;
  };

  walk(root);
  return found;
}

function normalizedOffsetToRawIndex(raw, targetNormOffset) {
  let norm = 0;
  let i = 0;
  while (i < raw.length && norm < targetNormOffset) {
    if (raw[i] === "\r" && raw[i + 1] === "\n") i += 2;
    else i += 1;
    norm += 1;
  }
  return i;
}

function firstEditablePositionIn(container) {
  const children = container.childNodes || [];
  if (children.length && children[0].nodeType === 3) {
    return { node: children[0], offset: 0 };
  }
  return { node: container, offset: 0 };
}

function endEditablePositionIn(container) {
  const children = container.childNodes || [];
  if (!children.length) return { node: container, offset: 0 };
  const lastIndex = children.length - 1;
  const last = children[lastIndex];
  if (isBrElement(last) && isTrailingBr(children, lastIndex)) {
    const prev = children[lastIndex - 1];
    if (prev?.nodeType === 3) return { node: prev, offset: prev.data.length };
    return { node: container, offset: lastIndex };
  }
  if (last.nodeType === 3) return { node: last, offset: last.data.length };
  if (last.nodeType === 1) return endEditablePositionIn(last);
  return { node: container, offset: children.length };
}

function offsetToDomPosition(root, targetOffset) {
  if (!root) return null;
  const children = root.childNodes || [];
  if (!children.length) return { node: root, offset: 0 };
  const clamped = Math.max(0, targetOffset);
  let offset = 0;
  let hasLine = false;
  let prevWasBlock = false;
  let lastValid = { node: root, offset: 0 };

  const walk = (container) => {
    const nodes = container.childNodes || [];
    for (let i = 0; i < nodes.length; i++) {
      const child = nodes[i];
      if (child.nodeType === 3) {
        const raw = String(child.data || "");
        const text = normalizeComposerNewlines(raw);
        if (!text) continue;
        if (prevWasBlock) {
          if (clamped === offset) return lastValid;
          offset += 1;
          prevWasBlock = false;
        }
        if (clamped <= offset + text.length) {
          return { node: child, offset: normalizedOffsetToRawIndex(raw, clamped - offset) };
        }
        offset += text.length;
        hasLine = true;
        lastValid = { node: child, offset: raw.length };
      } else if (isBrElement(child)) {
        if (prevWasBlock) {
          if (clamped === offset) return lastValid;
          offset += 1;
          prevWasBlock = false;
        }
        hasLine = true;
        const trailing = isTrailingBr(nodes, i);
        if (clamped === offset) {
          return trailing && nodes[i - 1]?.nodeType === 3
            ? { node: nodes[i - 1], offset: nodes[i - 1].data.length }
            : { node: container, offset: i };
        }
        if (!trailing) {
          offset += 1;
          lastValid = { node: container, offset: i + 1 };
          if (clamped === offset) return lastValid;
        } else {
          lastValid = { node: container, offset: i };
        }
      } else if (isBlockElement(child)) {
        if (hasLine) {
          if (clamped === offset) return lastValid;
          offset += 1;
        }
        prevWasBlock = false;
        if (clamped === offset) return firstEditablePositionIn(child);
        const inside = walk(child);
        if (inside) return inside;
        hasLine = true;
        prevWasBlock = true;
        lastValid = endEditablePositionIn(child);
      } else if (child.nodeType === 1) {
        if (prevWasBlock && child.childNodes?.length) {
          if (clamped === offset) return lastValid;
          offset += 1;
          prevWasBlock = false;
        }
        const inside = walk(child);
        if (inside) return inside;
      }
    }
    return null;
  };

  return walk(root) || endEditablePositionIn(root);
}

function detectPlaintextOnlySupport(el) {
  if (!el) return false;
  if (el.getAttribute?.("contenteditable") === "plaintext-only") {
    return el.contentEditable === "plaintext-only";
  }
  if (typeof document !== "undefined" && typeof document.createElement === "function") {
    const probe = document.createElement("div");
    probe.setAttribute("contenteditable", "plaintext-only");
    return probe.contentEditable === "plaintext-only";
  }
  return true;
}

function setComposerInputPlaceholder(el, text, key = null) {
  if (!el) return;
  const value = String(text ?? "");
  if (key && el.dataset) {
    el.dataset.i18nPlaceholder = key;
    if (!isTextControlElement(el)) el.dataset.i18nAria = key;
  }
  if (isTextControlElement(el)) {
    el.placeholder = value;
    return;
  }
  el.setAttribute?.("data-placeholder", value);
  el.setAttribute?.("aria-placeholder", value);
  el.setAttribute?.("aria-label", value);
}

function getComposerInputPlaceholder(el) {
  if (!el) return "";
  if (isTextControlElement(el)) return String(el.placeholder || "");
  return String(el.getAttribute?.("data-placeholder") ?? el.dataset?.placeholder ?? "");
}

function getComposerInputValue(el) {
  if (!el) return "";
  if (isTextControlElement(el)) return normalizeComposerNewlines(el.value);
  return readContentEditableText(el);
}

function normalizeEmptyComposerInput(el) {
  if (!el || isTextControlElement(el)) return false;
  if (readContentEditableText(el) !== "") return false;
  if (el.childNodes && el.childNodes.length > 0) {
    if (typeof el.replaceChildren === "function") el.replaceChildren();
    else el.textContent = "";
    setCachedComposerSelection(el, 0, 0, "none", 0);
    if (typeof document !== "undefined" && document.activeElement === el) {
      applyDomSelection(el, 0, 0, "none");
    }
    return true;
  }
  return false;
}

function setCachedComposerSelection(el, start, end, direction = "none", valueLength = null) {
  if (!el) return;
  const len = typeof valueLength === "number" ? valueLength : getComposerInputValue(el).length;
  COMPOSER_SELECTION_CACHE.set(el, { start, end, direction, valueLength: len });
}

function clearComposerPointerFocus(el) {
  const entry = el ? COMPOSER_POINTER_FOCUS.get(el) : null;
  if (!entry) return;
  if (entry.timer) clearTimeout(entry.timer);
  COMPOSER_POINTER_FOCUS.delete(el);
}

function noteComposerPointerFocus(el, { immediate = false } = {}) {
  if (!el || isTextControlElement(el)) return;
  if (typeof document !== "undefined" && document.activeElement === el) return;
  clearComposerPointerFocus(el);
  const timer = typeof setTimeout === "function"
    ? setTimeout(() => { COMPOSER_POINTER_FOCUS.delete(el); }, immediate ? 0 : 400)
    : null;
  COMPOSER_POINTER_FOCUS.set(el, { timer });
}

function consumeComposerPointerFocus(el) {
  if (!el || !COMPOSER_POINTER_FOCUS.has(el)) return false;
  clearComposerPointerFocus(el);
  return true;
}

function readLiveDomSelection(el) {
  if (!el || typeof window === "undefined" || typeof window.getSelection !== "function") return null;
  const sel = window.getSelection();
  if (!sel || sel.rangeCount === 0 || !sel.anchorNode || !sel.focusNode) return null;
  const anchorPos = domPositionToOffset(el, sel.anchorNode, sel.anchorOffset);
  const focusPos = domPositionToOffset(el, sel.focusNode, sel.focusOffset);
  if (anchorPos === null || focusPos === null) return null;
  const start = Math.min(anchorPos, focusPos);
  const end = Math.max(anchorPos, focusPos);
  const direction = anchorPos === focusPos ? "none" : (anchorPos > focusPos ? "backward" : "forward");
  return { start, end, direction };
}

function syncComposerSelectionCache(el) {
  if (!el || isTextControlElement(el)) return null;
  const live = readLiveDomSelection(el);
  if (live) {
    setCachedComposerSelection(el, live.start, live.end, live.direction);
    return live;
  }
  return COMPOSER_SELECTION_CACHE.get(el) || null;
}

function getComposerSelection(el) {
  const value = getComposerInputValue(el);
  const max = value.length;
  if (!el) return { start: 0, end: 0, direction: "none" };
  if (isTextControlElement(el)) {
    const start = Math.max(0, Math.min(max, Number(el.selectionStart) || 0));
    const end = Math.max(start, Math.min(max, Number(el.selectionEnd) || start));
    return { start, end, direction: el.selectionDirection || "none" };
  }
  const live = readLiveDomSelection(el);
  if (live) {
    const clamped = {
      start: Math.max(0, Math.min(max, live.start)),
      end: Math.max(0, Math.min(max, live.end)),
      direction: live.direction,
    };
    setCachedComposerSelection(el, clamped.start, clamped.end, clamped.direction, max);
    return clamped;
  }
  const cached = COMPOSER_SELECTION_CACHE.get(el);
  if (cached) {
    const start = Math.max(0, Math.min(max, cached.start));
    const end = Math.max(start, Math.min(max, cached.end));
    return { start, end, direction: cached.direction || "none" };
  }
  return { start: max, end: max, direction: "none" };
}

function applyDomSelection(el, start, end, direction = "none") {
  if (!el || typeof window === "undefined" || typeof window.getSelection !== "function") return false;
  const sel = window.getSelection();
  if (!sel) return false;
  const startPos = offsetToDomPosition(el, start);
  const endPos = offsetToDomPosition(el, end);
  if (!startPos || !endPos) return false;
  if (typeof sel.setBaseAndExtent === "function") {
    if (direction === "backward" && end > start) {
      sel.setBaseAndExtent(endPos.node, endPos.offset, startPos.node, startPos.offset);
    } else {
      sel.setBaseAndExtent(startPos.node, startPos.offset, endPos.node, endPos.offset);
    }
    return true;
  }
  if (typeof document !== "undefined" && typeof document.createRange === "function") {
    const range = document.createRange();
    range.setStart(startPos.node, startPos.offset);
    range.setEnd(endPos.node, endPos.offset);
    sel.removeAllRanges();
    sel.addRange(range);
    return true;
  }
  return false;
}

function setComposerSelection(el, start, end = start, direction = "none", { forceDom = false } = {}) {
  if (!el) return;
  const max = getComposerInputValue(el).length;
  const from = Math.max(0, Math.min(max, Number(start) || 0));
  const to = Math.max(from, Math.min(max, Number(end) || from));
  if (isTextControlElement(el)) {
    el.setSelectionRange?.(from, to, direction);
    return;
  }
  setCachedComposerSelection(el, from, to, direction, max);
  const isFocused = typeof document !== "undefined" && document.activeElement === el;
  if (forceDom || isFocused) {
    applyDomSelection(el, from, to, direction);
  }
}

function getComposerInputState(el) {
  const value = getComposerInputValue(el);
  const { start, end, direction } = getComposerSelection(el);
  return { value, selectionStart: start, selectionEnd: end, selectionDirection: direction };
}

function setComposerInputValue(el, value) {
  if (!el) return;
  const text = normalizeComposerNewlines(value);
  if (isTextControlElement(el)) {
    el.value = text;
    return;
  }
  if (!text) {
    if (typeof el.replaceChildren === "function") el.replaceChildren();
    if (el.nodeType !== 1 && typeof el.textContent === "string") el.textContent = "";
    else if (typeof el.replaceChildren !== "function") {
      if (typeof el.textContent === "string") el.textContent = "";
      else if (typeof el.value === "string") el.value = "";
    }
  } else if (typeof document !== "undefined" && typeof document.createTextNode === "function" &&
      typeof el.replaceChildren === "function") {
    if (text.endsWith("\n")) {
      el.replaceChildren(document.createTextNode(text), document.createElement("br"));
    } else {
      el.replaceChildren(document.createTextNode(text));
    }
  } else if (typeof el.textContent === "string") {
    el.textContent = text;
  } else if (typeof el.value === "string") {
    el.value = text;
  }
  const end = text.length;
  setCachedComposerSelection(el, end, end, "none", end);
  if (typeof document !== "undefined" && document.activeElement === el) {
    applyDomSelection(el, end, end, "none");
  }
}

function isApplyingComposerInputEdit(el) {
  return Boolean(el && (COMPOSER_EDIT_DEPTH.get(el) || 0) > 0);
}

function withProgrammaticEdit(el, fn) {
  const prev = COMPOSER_EDIT_DEPTH.get(el) || 0;
  COMPOSER_EDIT_DEPTH.set(el, prev + 1);
  try {
    return fn();
  } finally {
    if (prev <= 0) COMPOSER_EDIT_DEPTH.delete(el);
    else COMPOSER_EDIT_DEPTH.set(el, prev);
  }
}

function replaceComposerTextRange(el, from, to, text, start = from + text.length, end = start, direction = "none") {
  if (!el) return;
  const replacement = normalizeComposerNewlines(text);
  const current = getComposerInputValue(el);
  const safeFrom = Math.max(0, Math.min(current.length, Number(from) || 0));
  const safeTo = Math.max(safeFrom, Math.min(current.length, Number(to) || safeFrom));
  const expected = current.slice(0, safeFrom) + replacement + current.slice(safeTo);

  if (isTextControlElement(el)) {
    if (current.slice(safeFrom, safeTo) !== replacement) {
      el.setSelectionRange?.(safeFrom, safeTo);
      let inserted;
      try {
        inserted = document.execCommand?.("insertText", false, replacement);
      } catch {
        // Some browsers expose the command but disable it.
      }
      if (!inserted || normalizeComposerNewlines(el.value) !== expected) {
        if (typeof el.setRangeText === "function") el.setRangeText(replacement, safeFrom, safeTo, "preserve");
        else el.value = expected;
      }
    }
    el.setSelectionRange?.(start, end, direction);
    return;
  }

  withProgrammaticEdit(el, () => {
    if (current.slice(safeFrom, safeTo) !== replacement) {
      let applied = false;
      const canExec = typeof document !== "undefined" && typeof document.execCommand === "function" &&
        document.activeElement === el;
      if (canExec && applyDomSelection(el, safeFrom, safeTo, "forward")) {
        try {
          if (replacement === "") {
            applied = safeTo > safeFrom ? Boolean(document.execCommand("delete")) : true;
          } else {
            applied = Boolean(document.execCommand("insertText", false, replacement));
          }
        } catch {
          applied = false;
        }
      }
      if (!applied || getComposerInputValue(el) !== expected) {
        setComposerInputValue(el, expected);
      } else if (expected === "") {
        normalizeEmptyComposerInput(el);
      }
    }
    setComposerSelection(el, start, end, direction);
  });
}

function insertComposerPlainText(el, text) {
  if (!el) return;
  const plain = normalizeComposerNewlines(text);
  const { start, end } = getComposerSelection(el);
  const caret = start + plain.length;
  replaceComposerTextRange(el, start, end, plain, caret, caret, "none");
}

function htmlToPlainText(html) {
  if (!html) return "";
  if (typeof DOMParser === "function") {
    try {
      const doc = new DOMParser().parseFromString(String(html), "text/html");
      return readContentEditableText(doc.body);
    } catch {
      // Fall through to tag stripping when DOMParser is unavailable.
    }
  }
  return normalizeComposerNewlines(String(html).replace(/<br\s*\/?>/gi, "\n").replace(/<[^>]+>/g, ""));
}

function extractClipboardPlainText(clipboardData) {
  if (!clipboardData) return "";
  const plain = typeof clipboardData.getData === "function" ? clipboardData.getData("text/plain") : "";
  if (plain) return normalizeComposerNewlines(plain);
  const html = typeof clipboardData.getData === "function" ? clipboardData.getData("text/html") : "";
  if (html) return htmlToPlainText(html);
  return "";
}

function restoreComposerSelectionOnFocus(el, fallbackCached = null) {
  if (!el || isTextControlElement(el)) return null;
  const max = getComposerInputValue(el).length;
  if (max === 0) {
    setCachedComposerSelection(el, 0, 0, "none", 0);
    applyDomSelection(el, 0, 0, "none");
    return { start: 0, end: 0, direction: "none" };
  }
  const cached = fallbackCached || COMPOSER_SELECTION_CACHE.get(el);
  // Treat an uninitialized cache (or a 0/0 snapshot captured while the draft was empty)
  // as end-of-draft on non-pointer focus so programmatic .focus() / Tab does not drop the
  // caret at offset 0. An explicit caret at 0 captured on a non-empty draft is preserved.
  const hasInitializedCache = Boolean(
    cached && !(cached.start === 0 && cached.end === 0 && (cached.valueLength ?? 0) === 0)
  );
  const target = hasInitializedCache
    ? {
        start: Math.max(0, Math.min(max, cached.start)),
        end: Math.max(0, Math.min(max, cached.end)),
        direction: cached.direction || "none",
      }
    : { start: max, end: max, direction: "none" };
  setCachedComposerSelection(el, target.start, target.end, target.direction, max);
  applyDomSelection(el, target.start, target.end, target.direction);
  return target;
}

function focusComposerInput(el, { preventScroll = false, toEnd = false, restoreSelection = true } = {}) {
  if (!el) return;
  const wasFocused = typeof document !== "undefined" && document.activeElement === el;
  if (wasFocused) syncComposerSelectionCache(el);
  const cachedBeforeFocus = !isTextControlElement(el) ? COMPOSER_SELECTION_CACHE.get(el) : null;
  clearComposerPointerFocus(el);
  if (preventScroll) el.focus?.({ preventScroll: true });
  else el.focus?.();
  if (isTextControlElement(el)) {
    if (toEnd) {
      const end = String(el.value || "").length;
      el.setSelectionRange?.(end, end);
    }
    return;
  }
  if (toEnd) {
    const end = getComposerInputValue(el).length;
    setComposerSelection(el, end, end, "none", { forceDom: true });
  } else if (restoreSelection) {
    restoreComposerSelectionOnFocus(el, cachedBeforeFocus);
  } else {
    syncComposerSelectionCache(el);
  }
}

function initComposerInput(el) {
  if (!el || isTextControlElement(el)) return "textarea";
  const mode = detectPlaintextOnlySupport(el) ? "plaintext-only" : "true";
  if (el.getAttribute?.("contenteditable") !== mode) {
    el.setAttribute?.("contenteditable", mode);
  }
  normalizeEmptyComposerInput(el);
  return mode;
}

export {
  normalizeComposerNewlines,
  detectPlaintextOnlySupport,
  initComposerInput,
  setComposerInputPlaceholder,
  getComposerInputPlaceholder,
  normalizeEmptyComposerInput,
  getComposerInputValue,
  setComposerInputValue,
  getComposerSelection,
  setComposerSelection,
  syncComposerSelectionCache,
  noteComposerPointerFocus,
  clearComposerPointerFocus,
  consumeComposerPointerFocus,
  restoreComposerSelectionOnFocus,
  getComposerInputState,
  replaceComposerTextRange,
  insertComposerPlainText,
  extractClipboardPlainText,
  focusComposerInput,
  isApplyingComposerInputEdit,
};
