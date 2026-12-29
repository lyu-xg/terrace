import {
  EditorView, ViewPlugin, Decoration, WidgetType, keymap,
  EditorState, EditorSelection, StateField, StateEffect, Annotation, Transaction, Prec,
  history, historyKeymap, defaultKeymap, indentMore, indentLess,
  Language, syntaxTree, syntaxHighlighting, HighlightStyle, indentUnit,
  markdownLanguage, insertNewlineContinueMarkup, deleteMarkupBackward, tags,
} from "../vendor/codemirror/codemirror.min.js";

// ---------------------------------------------------------------------------
// Live-preview Markdown editor for Notes (CodeMirror 6)
// ---------------------------------------------------------------------------
// The Markdown text is the document: nothing is parsed into another model and
// serialized back, so a note round-trips byte for byte. Markup is hidden on
// lines the caret is not on, and tables, math, images, rules and task boxes
// render as widgets until the caret enters them. Nothing in a note runs as
// script: widgets are built from text nodes, KaTeX (trust off) and the app's
// Markdown renderer, and links open only for http, https, mailto and #.

const External = Annotation.define();
const setFocused = StateEffect.define();

const SAFE_LINK_RE = /^(?:https?:\/\/|mailto:)[^\s]*$/i;
// Only inline raster images render: a remote URL would be fetched (a tracking pixel, a LAN
// address) as soon as the note opened, and SVG is a document. Remote images stay links.
const SAFE_IMAGE_RE = /^data:image\/(?:png|jpe?g|gif|webp|avif|bmp);base64,[a-z0-9+/=\s]+$/i;

function terraceMath() {
  return typeof window !== "undefined" ? window.TerraceMath : null;
}

// Returns a URL the editor may open, or null.
function safeHref(url) {
  const value = String(url || "").trim();
  if (value.startsWith("#")) return value;
  return SAFE_LINK_RE.test(value) ? value : null;
}

function safeImageSrc(url) {
  const value = String(url || "").trim();
  return SAFE_IMAGE_RE.test(value) ? value.replace(/\s+/g, "") : null;
}

// ---------------------------------------------------------------------------
// Math syntax, with the same delimiters as the chat renderer (static/math.js)
// ---------------------------------------------------------------------------
const mathExtension = {
  defineNodes: [
    { name: "InlineMath" }, { name: "InlineMathMark" },
    { name: "BlockMath", block: true }, { name: "BlockMathMark" },
  ],
  parseInline: [{
    name: "InlineMath",
    before: "Escape",
    parse(cx, next, pos) {
      if (next !== 36 /* $ */ && next !== 92 /* \ */) return -1;
      const idx = pos - cx.offset;
      const match = terraceMath()?.matchInlineAt(cx.text, idx);
      if (!match || match.skip || !match.html || match.end - idx < 3) return -1;
      const open = cx.text[idx] === "\\" || cx.text[idx + 1] === "$" ? 2 : 1;
      const end = cx.offset + match.end;
      return cx.addElement(cx.elt("InlineMath", pos, end, [
        cx.elt("InlineMathMark", pos, pos + open),
        cx.elt("InlineMathMark", end - open, end),
      ]));
    },
  }],
  parseBlock: [{
    name: "BlockMath",
    // A paragraph that opens with $$ or \[ becomes display math when a line closes it.
    leaf(cx, leaf) {
      const open = /^(\$\$|\\\[)/.exec(leaf.content)?.[1];
      if (!open) return null;
      const close = open === "$$" ? "$$" : "\\]";
      const closesAt = (text, from) => {
        const trimmed = text.trimEnd();
        return trimmed.length >= from + 2 && trimmed.endsWith(close) && trimmed[trimmed.length - 3] !== "\\"
          ? trimmed.length : -1;
      };
      const finishAt = (end, closeEnd) => {
        cx.addLeafElement(leaf, cx.elt("BlockMath", leaf.start, end, [
          cx.elt("BlockMathMark", leaf.start, leaf.start + 2),
          cx.elt("BlockMathMark", closeEnd - 2, closeEnd),
        ]));
      };
      const firstClose = closesAt(leaf.content, 2);
      const singleLine = firstClose !== -1 && firstClose > 4;
      return {
        nextLine(cx, line) {
          if (singleLine) {
            finishAt(leaf.start + firstClose, leaf.start + firstClose);
            return true;
          }
          const lineText = line.text.slice(line.pos);
          const closeEnd = closesAt(lineText, 0);
          if (closeEnd === -1) return false;
          const start = cx.lineStart + line.pos;
          cx.nextLine();
          finishAt(start + closeEnd, start + closeEnd);
          return true;
        },
        finish() {
          if (!singleLine) return false;
          finishAt(leaf.start + firstClose, leaf.start + firstClose);
          return true;
        },
      };
    },
    before: "SetextHeading",
  }],
};

const noteLanguage = new Language(markdownLanguage.data, markdownLanguage.parser.configure([mathExtension]), [], "markdown");

// ---------------------------------------------------------------------------
// Widgets
// ---------------------------------------------------------------------------
class TaskWidget extends WidgetType {
  constructor(checked) {
    super();
    this.checked = checked;
  }
  eq(other) { return other.checked === this.checked; }
  toDOM(view) {
    const box = document.createElement("span");
    box.className = "cm-md-task";
    box.setAttribute("role", "checkbox");
    box.setAttribute("aria-checked", String(this.checked));
    box.dataset.checked = String(this.checked);
    box.addEventListener("mousedown", (event) => {
      if (event.button !== 0) return;
      event.preventDefault();
      const pos = view.posAtDOM(box);
      const marker = view.state.sliceDoc(pos, pos + 3);
      if (!/^\[[ xX]\]$/.test(marker)) return;
      view.dispatch({ changes: { from: pos + 1, to: pos + 2, insert: this.checked ? " " : "x" }, userEvent: "input.toggle" });
    });
    return box;
  }
  ignoreEvent() { return true; }
}

class BulletWidget extends WidgetType {
  constructor(depth) {
    super();
    this.depth = depth;
  }
  eq(other) { return other.depth === this.depth; }
  toDOM() {
    const dot = document.createElement("span");
    dot.className = this.depth % 2 ? "cm-md-bullet is-hollow" : "cm-md-bullet";
    dot.setAttribute("aria-hidden", "true");
    return dot;
  }
}

class RuleWidget extends WidgetType {
  eq() { return true; }
  toDOM() {
    const hr = document.createElement("span");
    hr.className = "cm-md-hr";
    hr.setAttribute("role", "separator");
    return hr;
  }
}

class ImageWidget extends WidgetType {
  constructor(src, alt) {
    super();
    this.src = src;
    this.alt = alt;
  }
  eq(other) { return other.src === this.src && other.alt === this.alt; }
  toDOM() {
    const img = document.createElement("img");
    img.className = "cm-md-image";
    img.alt = this.alt;
    img.title = this.alt;
    img.loading = "lazy";
    img.decoding = "async";
    img.referrerPolicy = "no-referrer";
    img.src = this.src;
    return img;
  }
}

// HTML from KaTeX (trust off) or from the app's own Markdown renderer.
class HtmlWidget extends WidgetType {
  constructor(source, html, kind) {
    super();
    this.source = source;
    this.html = html;
    this.kind = kind;
  }
  eq(other) { return other.source === this.source && other.kind === this.kind; }
  toDOM(view) {
    const block = this.kind !== "math-inline";
    const el = document.createElement(block ? "div" : "span");
    el.className = `cm-md-widget cm-md-${this.kind}${block ? " md-body" : ""}`;
    el.innerHTML = this.html;
    if (block) {
      // A click puts the caret into the source, which reveals it for editing.
      el.addEventListener("mousedown", (event) => {
        if (event.button !== 0 || event.target.closest("a[href], button, .md-mermaid-viewport")) return;
        event.preventDefault();
        const pos = view.posAtDOM(el);
        view.dispatch({ selection: { anchor: pos } });
        view.focus();
      });
    }
    return el;
  }
  // Block widgets handle their own clicks; a click on inline math lets the editor place the caret.
  ignoreEvent() { return this.kind !== "math-inline"; }
}

// ---------------------------------------------------------------------------
// Decorations
// ---------------------------------------------------------------------------
const hide = Decoration.replace({});
const lineClass = (cls) => Decoration.line({ class: cls });
const markClass = (cls, attributes) => Decoration.mark({ class: cls, attributes });

function activeLines(state, focused) {
  const lines = new Set();
  if (!focused) return lines;
  for (const range of state.selection.ranges) {
    const first = state.doc.lineAt(range.from).number;
    const last = state.doc.lineAt(range.to).number;
    for (let n = first; n <= last; n++) lines.add(n);
  }
  return lines;
}

function selectionTouches(state, from, to, focused) {
  return focused && state.selection.ranges.some((range) => range.to >= from && range.from <= to);
}

function childText(state, node, name) {
  const child = node.getChild(name);
  return child ? state.sliceDoc(child.from, child.to) : "";
}

// The selection's end is exclusive. In particular, a caret at the first body
// character must not reveal the prefix or move the text under the pointer.
function editingPrefix(state, from, to, focused) {
  return focused && state.selection.ranges.some((r) =>
    r.from < to && (r.empty ? r.from >= from : r.to > from));
}

// Reserve the same column for every number, including across 9 → 10.
function orderedDigits(list) {
  let digits = 1;
  for (const item of list.getChildren("ListItem")) {
    const mark = item.getChild("ListMark");
    if (mark) digits = Math.max(digits, mark.to - mark.from - 1);
  }
  return digits;
}

function decorateListItem(state, item, lists, focused, decos) {
  const mark = item.getChild("ListMark");
  if (!mark) return null;
  const line = state.doc.lineAt(mark.from);
  const depth = lists.length - 1;
  const digits = lists[depth];
  // A later paragraph can also parse as a Task. Never hide across a newline.
  const marker = item.getChild("Task")?.getChild("TaskMarker");
  const task = marker && marker.from < line.to ? marker : null;
  const afterSpace = (pos) => pos + (/^[ \t]/.test(state.doc.sliceString(pos, pos + 1)) ? 1 : 0);
  const markEnd = afterSpace(task?.to ?? mark.to);
  const kind = digits ? "ordered" : "bullet";
  const classes = `cm-md-list-${kind}${task ? " cm-md-list-task" : ""}`;
  let style = `--list-depth: ${depth}`;
  if (digits) style += `; --list-number-w: max(24px, ${digits}ch + 12px)`;
  const decorate = (name) => Decoration.line({ class: `${name} ${classes}`, attributes: { style } });

  if (!editingPrefix(state, line.from, markEnd, focused)) {
    decos.push(decorate("cm-md-list-item").range(line.from));
    // Quote and sibling markers on the same line have their own decorations.
    const prefix = line.text.slice(0, mark.from - line.from);
    const leading = prefix.trimEnd().length;
    const start = line.from + (leading ? leading + 1 : 0);
    if (start < mark.from) decos.push(hide.range(start, mark.from));
    if (digits) {
      decos.push(markClass("cm-md-list-number").range(mark.from, mark.to));
      const end = task?.from ?? markEnd;
      if (end > mark.to) decos.push(hide.range(mark.to, end));
    } else if (task) {
      decos.push(hide.range(mark.from, task.from));
    } else {
      decos.push(Decoration.replace({ widget: new BulletWidget(depth) }).range(mark.from, markEnd));
    }
    if (task) {
      const checked = /x/i.test(state.sliceDoc(task.from, task.to));
      decos.push(Decoration.replace({ widget: new TaskWidget(checked) }).range(task.from, markEnd));
      if (checked && markEnd < line.to) decos.push(markClass("cm-md-task-done").range(markEnd, line.to));
    }
  }
  return {
    from: line.from, to: item.to, indent: afterSpace(mark.to) - line.from,
    continuation: decorate("cm-md-list-continuation"),
  };
}

function buildDecorations(state, focused, renderBlock) {
  const decos = [];
  const doc = state.doc;
  const active = activeLines(state, focused);
  const isActive = (pos) => active.has(doc.lineAt(pos).number);
  const addLines = (from, to, deco) => {
    for (let pos = from; pos <= to;) {
      const line = doc.lineAt(pos);
      decos.push(deco.range(line.from));
      pos = line.to + 1;
    }
  };
  // Hides a mark and, when asked, the one space that follows it.
  const hideMark = (from, to, withSpace = false) => {
    if (withSpace && doc.sliceString(to, to + 1) === " ") to += 1;
    if (to > from) decos.push(hide.range(from, to));
  };
  const items = [];
  const lists = []; // Per nesting level: zero for bullets, digit count for ordered lists.

  syntaxTree(state).iterate({
    enter(node) {
      const { name, from, to } = node;
      switch (name) {
        case "BulletList":
        case "OrderedList":
          lists.push(name === "OrderedList" ? orderedDigits(node.node) : 0);
          return;
        case "ATXHeading1": case "ATXHeading2": case "ATXHeading3":
        case "ATXHeading4": case "ATXHeading5": case "ATXHeading6": {
          decos.push(lineClass(`cm-md-h cm-md-h${name.slice(-1)}`).range(doc.lineAt(from).from));
          if (!isActive(from)) {
            const marks = node.node.getChildren("HeaderMark");
            marks.forEach((mark, i) => {
              if (i === 0) hideMark(mark.from, mark.to, true);
              else hideMark(doc.sliceString(mark.from - 1, mark.from) === " " ? mark.from - 1 : mark.from, mark.to);
            });
          }
          return;
        }
        case "SetextHeading1": case "SetextHeading2": {
          const mark = node.node.getChild("HeaderMark");
          addLines(from, mark ? Math.max(from, mark.from - 1) : to, lineClass(`cm-md-h cm-md-h${name.slice(-1)}`));
          if (mark) decos.push(lineClass("cm-md-setext-mark").range(doc.lineAt(mark.from).from));
          return;
        }
        case "Emphasis": case "StrongEmphasis": case "Strikethrough": case "InlineCode": {
          const cls = { Emphasis: "cm-md-em", StrongEmphasis: "cm-md-strong", Strikethrough: "cm-md-strike", InlineCode: "cm-md-code" }[name];
          decos.push(markClass(cls).range(from, to));
          const markName = { Emphasis: "EmphasisMark", StrongEmphasis: "EmphasisMark", Strikethrough: "StrikethroughMark", InlineCode: "CodeMark" }[name];
          if (!isActive(from)) for (const mark of node.node.getChildren(markName)) hideMark(mark.from, mark.to);
          return name === "InlineCode" ? false : undefined;
        }
        case "Link": {
          const marks = node.node.getChildren("LinkMark");
          const href = safeHref(childText(state, node.node, "URL"));
          const labelEnd = marks[1]?.from ?? to;
          if (marks[0] && labelEnd > marks[0].to) {
            decos.push(markClass("cm-md-link", href ? { "data-href": href, title: href } : undefined).range(marks[0].to, labelEnd));
          }
          if (!isActive(from) && marks.length >= 2) {
            hideMark(marks[0].from, marks[0].to);
            hideMark(marks[1].from, to);
          }
          return;
        }
        case "Autolink": {
          const href = safeHref(childText(state, node.node, "URL"));
          decos.push(markClass("cm-md-link", href ? { "data-href": href, title: href } : undefined).range(from, to));
          if (!isActive(from)) for (const mark of node.node.getChildren("LinkMark")) hideMark(mark.from, mark.to);
          return false;
        }
        case "URL": {
          const parent = node.node.parent?.name;
          if (parent === "Link" || parent === "Image" || parent === "Autolink" || parent === "LinkReference") return;
          const href = safeHref(state.sliceDoc(from, to));
          decos.push(markClass("cm-md-link", href ? { "data-href": href, title: href } : undefined).range(from, to));
          return;
        }
        case "Image": {
          const src = safeImageSrc(childText(state, node.node, "URL"));
          const marks = node.node.getChildren("LinkMark");
          const alt = marks.length >= 2 ? state.sliceDoc(marks[0].to, marks[1].from) : "";
          if (src && !selectionTouches(state, from, to, focused) && doc.lineAt(from).number === doc.lineAt(to).number) {
            decos.push(Decoration.replace({ widget: new ImageWidget(src, alt) }).range(from, to));
            return false;
          }
          // Any other image shows its source; an http(s) one opens as a link, never loads.
          const href = safeHref(childText(state, node.node, "URL"));
          decos.push(markClass(href ? "cm-md-image-src cm-md-link" : "cm-md-image-src", href ? { "data-href": href, title: href } : undefined).range(from, to));
          return false;
        }
        case "ListItem": {
          const item = decorateListItem(state, node.node, lists, focused, decos);
          if (item) items.push(item);
          return;
        }
        case "Blockquote":
          addLines(from, to, lineClass("cm-md-quote"));
          return;
        case "QuoteMark":
          if (!isActive(from)) hideMark(from, to, true);
          return;
        case "FencedCode": {
          const closed = node.node.getChildren("CodeMark").length === 2;
          if (renderBlock && /^mermaid(?:\s|$)/i.test(childText(state, node.node, "CodeInfo")) &&
              closed && !selectionTouches(state, from, to, focused)) {
            const source = state.sliceDoc(from, to);
            const widget = new HtmlWidget(source, renderBlock(source), "mermaid");
            const block = doc.lineAt(from).from === from && doc.lineAt(to).to === to;
            decos.push(Decoration.replace({ widget, block }).range(from, to));
            return false;
          }
          addLines(from, to, lineClass("cm-md-codeblock"));
          const first = doc.lineAt(from);
          const last = doc.lineAt(to);
          decos.push(lineClass("cm-md-fence cm-md-fence-start").range(first.from));
          if (closed) decos.push(lineClass("cm-md-fence cm-md-fence-end").range(last.from));
          return false;
        }
        case "CodeBlock":
          addLines(from, to, lineClass("cm-md-codeblock cm-md-indented"));
          return false;
        case "HorizontalRule":
          if (!isActive(from)) decos.push(Decoration.replace({ widget: new RuleWidget() }).range(from, to));
          return false;
        case "Table": {
          const source = state.sliceDoc(from, to);
          if (renderBlock && !selectionTouches(state, from, to, focused)) {
            const block = doc.lineAt(from).from === from && doc.lineAt(to).to === to;
            decos.push(Decoration.replace({ widget: new HtmlWidget(source, renderBlock(source), "table"), block }).range(from, to));
          } else {
            addLines(from, to, lineClass("cm-md-table-src"));
          }
          return false;
        }
        case "BlockMath": {
          const source = state.sliceDoc(from, to);
          const tex = source.slice(2, -2);
          const math = terraceMath();
          if (math && !selectionTouches(state, from, to, focused)) {
            const block = doc.lineAt(from).from === from && doc.lineAt(to).to === to;
            decos.push(Decoration.replace({ widget: new HtmlWidget(source, math.renderDisplay(tex), "math-block"), block }).range(from, to));
          } else {
            addLines(from, to, lineClass("cm-md-math-src"));
          }
          return false;
        }
        case "InlineMath": {
          const source = state.sliceDoc(from, to);
          const display = source.startsWith("$$") || source.startsWith("\\[");
          const math = terraceMath();
          if (math && !selectionTouches(state, from, to, focused)) {
            const html = display ? math.renderDisplay(source.slice(2, -2), { inline: true }) : math.renderInlineMath(source.slice(source.startsWith("\\") ? 2 : 1, source.startsWith("\\") ? -2 : -1));
            decos.push(Decoration.replace({ widget: new HtmlWidget(source, html, "math-inline") }).range(from, to));
          } else {
            decos.push(markClass("cm-md-math-src").range(from, to));
          }
          return false;
        }
        case "HTMLBlock": case "HTMLTag": case "Comment": case "CommentBlock": case "ProcessingInstruction":
          decos.push(markClass("cm-md-html").range(from, to));
          return false;
        case "Escape":
          if (!isActive(from)) hideMark(from, from + 1);
          return false;
        case "LinkReference":
          addLines(from, to, lineClass("cm-md-linkref"));
          return false;
        default:
          return undefined;
      }
    },
    leave(node) {
      if (node.name === "BulletList" || node.name === "OrderedList") lists.pop();
    },
  });
  // List items arrive in document order. Give each physical continuation
  // only its innermost item's column, even after a nested list ends.
  const stack = [];
  let next = 0, pos = 0;
  for (const text of doc.iterLines()) {
    while (stack.length && stack.at(-1).to < pos) stack.pop();
    while (next < items.length && items[next].from === pos) stack.push(items[next++]);
    const item = stack.at(-1);
    if (!text && !isActive(pos)) {
      const raw = syntaxAncestors(state, pos, -1).some((name) => LITERAL_BLOCKS.has(name) || name === "Table");
      if (!raw) decos.push(lineClass("cm-md-blank").range(pos));
    }
    if (item && pos > item.from) {
      const indent = Math.min(item.indent, text.match(/^[ \t]*/)[0].length);
      if (!editingPrefix(state, pos, pos + indent, focused)) {
        decos.push(item.continuation.range(pos));
        if (indent) decos.push(hide.range(pos, pos + indent));
      }
    }
    pos += text.length + 1;
  }
  return Decoration.set(decos, true);
}

function livePreview(renderBlock) {
  return StateField.define({
    create(state) {
      return { focused: false, decorations: buildDecorations(state, false, renderBlock) };
    },
    update(value, tr) {
      let focused = value.focused;
      for (const effect of tr.effects) if (effect.is(setFocused)) focused = effect.value;
      const treeChanged = syntaxTree(tr.state) !== syntaxTree(tr.startState);
      if (!tr.docChanged && !tr.selection && !treeChanged && focused === value.focused) return value;
      return { focused, decorations: buildDecorations(tr.state, focused, renderBlock) };
    },
    provide: (field) => EditorView.decorations.from(field, (value) => value.decorations),
  });
}

const highlight = HighlightStyle.define([
  { tag: tags.monospace, class: "cm-md-code-text" },
  { tag: tags.url, class: "cm-md-url" },
  { tag: tags.processingInstruction, class: "cm-md-markup" },
  { tag: tags.meta, class: "cm-md-markup" },
  { tag: tags.contentSeparator, class: "cm-md-markup" },
  { tag: tags.quote, class: "cm-md-quote-text" },
]);

// ---------------------------------------------------------------------------
// Editing helpers: shortcuts as you type, formatting keys, the slash menu
// ---------------------------------------------------------------------------
// "[] " or "[ ] " at the start of a line (or after a bullet) becomes a task.
// The syntax nodes around pos, innermost first.
function syntaxAncestors(state, pos, side) {
  const names = [];
  for (let node = syntaxTree(state).resolveInner(pos, side); node; node = node.parent) names.push(node.name);
  return names;
}

const LITERAL_BLOCKS = new Set(["FencedCode", "CodeBlock", "HTMLBlock", "CommentBlock", "BlockMath", "InlineCode", "InlineMath"]);

function taskShortcut(view, from, to, text) {
  if (!text.endsWith(" ") || text.includes("\n") || view.composing || from !== to) return false;
  if (syntaxAncestors(view.state, from, -1).some((name) => LITERAL_BLOCKS.has(name))) return false;
  const line = view.state.doc.lineAt(from);
  const before = view.state.sliceDoc(line.from, from) + text.slice(0, -1);
  const match = /^(\s*)(?:[-*+] )?\[ ?\]$/.exec(before);
  if (!match) return false;
  const start = line.from + match[1].length;
  const insert = "- [ ] ";
  view.dispatch({
    changes: { from: start, to: from, insert },
    selection: { anchor: start + insert.length },
    userEvent: "input.type",
  });
  return true;
}

function toggleWrap(marker) {
  return (view) => {
    const { state } = view;
    const len = marker.length;
    view.dispatch(state.changeByRange((range) => {
      const before = state.sliceDoc(range.from - len, range.from);
      const after = state.sliceDoc(range.to, range.to + len);
      if (before === marker && after === marker) {
        return {
          changes: [{ from: range.from - len, to: range.from }, { from: range.to, to: range.to + len }],
          range: EditorSelection.range(range.from - len, range.to - len),
        };
      }
      return {
        changes: [{ from: range.from, insert: marker }, { from: range.to, insert: marker }],
        range: EditorSelection.range(range.from + len, range.to + len),
      };
    }), { userEvent: "input.format" });
    return true;
  };
}

// Enter on an empty top-level item ends the list with a blank line, so the next
// paragraph does not continue the last item (Markdown's lazy continuation).
function exitEmptyListItem(view) {
  const { state } = view;
  const range = state.selection.main;
  if (state.selection.ranges.length > 1 || !range.empty) return false;
  const line = state.doc.lineAt(range.head);
  if (range.head !== line.to || !/^(?:[-*+]|\d+[.)])(?: \[[ xX]\])?[ \t]*$/.test(line.text) || line.number === 1) return false;
  const previous = state.doc.line(line.number - 1).text;
  if (!previous.trim()) return false;
  // Only a real list item: "2024." ending a paragraph, or "+" in a diff code block, is text.
  const names = syntaxAncestors(state, line.from, 1);
  if (names[0] !== "ListMark" || names.some((name) => LITERAL_BLOCKS.has(name))) return false;
  view.dispatch({
    changes: { from: line.from, to: line.to, insert: "\n" },
    selection: { anchor: line.from + 1 },
    userEvent: "input",
  });
  return true;
}

function onListLine(state) {
  return state.selection.ranges.every((range) => /^\s*(?:[-*+]|\d+[.)])\s/.test(state.doc.lineAt(range.head).text));
}

const SLASH_ITEMS = [
  { id: "h1", insert: "# ", keys: "heading title h1 标题" },
  { id: "h2", insert: "## ", keys: "heading subtitle h2 标题" },
  { id: "h3", insert: "### ", keys: "heading h3 标题" },
  { id: "bullet", insert: "- ", keys: "bullet list unordered 列表" },
  { id: "number", insert: "1. ", keys: "numbered ordered list 编号 列表" },
  { id: "task", insert: "- [ ] ", keys: "todo task checkbox 待办 任务" },
  { id: "quote", insert: "> ", keys: "quote blockquote 引用" },
  { id: "code", insert: "```\n", after: "\n```", keys: "code block fence 代码" },
  { id: "math", insert: "$$\n", after: "\n$$", keys: "math latex formula equation 公式 数学" },
  { id: "table", insert: "| ", after: " |  |\n| --- | --- |\n|  |  |", keys: "table grid 表格" },
  { id: "divider", insert: "---\n", keys: "divider rule hr line 分割线" },
];

class SlashMenu {
  constructor(view, label) {
    this.view = view;
    this.label = label;
    this.from = -1;
    this.index = 0;
    this.items = [];
    this.dom = document.createElement("ul");
    this.dom.className = "cm-md-slash";
    this.dom.setAttribute("role", "listbox");
    this.dom.hidden = true;
    this.dom.addEventListener("mousedown", (event) => {
      event.preventDefault();
      const option = event.target.closest("[data-slash]");
      if (option) this.apply(Number(option.dataset.slash));
    });
    view.dom.append(this.dom);
    // A composition that commits the text it showed may bring no update, so filter at its end.
    this.onCompositionEnd = () => setTimeout(() => {
      if (!view.composing) this.refresh(view.state);
    });
    view.contentDOM.addEventListener("compositionend", this.onCompositionEnd);
  }

  get open() { return this.from >= 0; }

  update(update) {
    const { state } = update;
    const head = state.selection.main.head;
    // A menu already open follows its "/" through the edit; one opened now is already in place.
    if (this.open && update.docChanged) this.from = update.changes.mapPos(this.from, -1);
    if (update.docChanged && !this.open && !update.view.composing) {
      // Open when "/" was just typed at the start of a line (after any indentation).
      let typed = -1;
      update.changes.iterChanges((fromA, toA, fromB, toB, inserted) => {
        if (inserted.toString() === "/" && toB === head) typed = fromB;
      });
      // Not inside code, math or HTML, where "/" is just text.
      if (typed >= 0 && /^\s*$/.test(state.sliceDoc(state.doc.lineAt(typed).from, typed)) &&
          !syntaxAncestors(state, typed, 1).some((name) => LITERAL_BLOCKS.has(name))) {
        this.from = typed;
        this.index = 0;
      }
    }
    if (!this.open) return;
    // Pinyin and other intermediate composition text is not the query yet.
    if (update.view.composing) return;
    this.refresh(state);
  }

  refresh(state) {
    if (!this.open) return;
    const head = state.selection.main.head;
    const line = state.doc.lineAt(this.from);
    const query = state.sliceDoc(this.from + 1, head);
    if (state.sliceDoc(this.from, this.from + 1) !== "/" || head <= this.from || head > line.to ||
        /\s/.test(query) || !state.selection.main.empty) {
      this.close();
      return;
    }
    const q = query.toLocaleLowerCase();
    this.items = SLASH_ITEMS.filter((item) => !q || item.id.startsWith(q) || item.keys.includes(q) ||
      this.label(item.id).toLocaleLowerCase().includes(q));
    if (!this.items.length) {
      this.close();
      return;
    }
    this.index = Math.min(this.index, this.items.length - 1);
    this.render();
  }

  render() {
    this.dom.replaceChildren(...this.items.map((item, i) => {
      const li = document.createElement("li");
      li.setAttribute("role", "option");
      li.dataset.slash = String(i);
      li.className = "cm-md-slash-item";
      li.setAttribute("aria-selected", String(i === this.index));
      const name = document.createElement("span");
      name.textContent = this.label(item.id);
      const hint = document.createElement("code");
      hint.textContent = item.insert.trim().split("\n")[0] || item.insert;
      li.append(name, hint);
      return li;
    }));
    this.dom.hidden = false;
    this.view.requestMeasure({
      // The menu may close before the measure runs.
      read: () => this.open ? {
        at: this.view.coordsAtPos(this.from),
        box: this.view.dom.getBoundingClientRect(),
        width: this.dom.offsetWidth,
        height: this.dom.offsetHeight,
      } : null,
      // Below the line when it fits, otherwise above it; always inside the column.
      write: (measured) => {
        const { at, box, width, height } = measured || {};
        if (!at || !this.open) return;
        const below = at.bottom - box.top + 4;
        const above = at.top - box.top - 4 - height;
        const top = below + height <= box.height || above < 0 ? below : above;
        this.dom.style.top = `${Math.max(0, Math.min(top, box.height - height))}px`;
        this.dom.style.left = `${Math.max(0, Math.min(at.left - box.left, box.width - width))}px`;
      },
    });
  }

  move(step) {
    if (!this.open) return false;
    this.index = (this.index + step + this.items.length) % this.items.length;
    this.render();
    return true;
  }

  apply(index = this.index) {
    const item = this.items[index];
    if (!this.open || !item) return false;
    const head = this.view.state.selection.main.head;
    const from = this.from;
    this.close();
    this.view.dispatch({
      changes: { from, to: head, insert: item.insert + (item.after || "") },
      selection: { anchor: from + item.insert.length },
      userEvent: "input.slash",
    });
    this.view.focus();
    return true;
  }

  close() {
    this.from = -1;
    this.dom.hidden = true;
    return true;
  }

  destroy() {
    this.close();
    this.view.contentDOM.removeEventListener("compositionend", this.onCompositionEnd);
    this.dom.remove();
  }
}

function slashMenu(label) {
  const plugin = ViewPlugin.define((view) => new SlashMenu(view, label));
  const withMenu = (fn) => (view) => {
    const menu = view.plugin(plugin);
    return Boolean(menu?.open) && fn(menu);
  };
  return [
    plugin,
    Prec.highest(keymap.of([
      { key: "ArrowDown", run: withMenu((m) => m.move(1)) },
      { key: "ArrowUp", run: withMenu((m) => m.move(-1)) },
      { key: "Enter", run: withMenu((m) => m.apply()) },
      { key: "Tab", run: withMenu((m) => m.apply()) },
      { key: "Escape", run: withMenu((m) => m.close()) },
    ])),
  ];
}

// Opens a rendered link on click when its line shows rendered text, or on
// Ctrl/⌘-click anywhere. "#" links stay in the app (thread links use them).
function linkClicks() {
  // The press decides (before it would move the caret and reveal the line); the click opens.
  let pressed = null;
  return EditorView.domEventHandlers({
    mousedown(event, view) {
      pressed = null;
      const link = event.target.closest?.(".cm-md-link");
      if (!link || event.button !== 0) return false;
      const href = link.dataset.href;
      const pos = view.posAtDOM(link);
      const lineActive = view.hasFocus && view.state.selection.ranges.some((r) =>
        view.state.doc.lineAt(r.head).number === view.state.doc.lineAt(pos).number);
      if (!href || (lineActive && !(event.metaKey || event.ctrlKey))) return false;
      event.preventDefault();
      pressed = { link, href };
      return true;
    },
    click(event) {
      const press = pressed;
      pressed = null;
      if (!press || event.button !== 0 || !press.link.contains(event.target)) return false;
      event.preventDefault();
      if (press.href.startsWith("#")) window.location.hash = press.href;
      else window.open(press.href, "_blank", "noopener,noreferrer");
      return true;
    },
  });
}

// Shift and Alt variants of the app's Ctrl/⌘ shortcuts (J, K, P, \) belong to the
// browser, so the editor gives up its default bindings for them.
const APP_KEYS = new Set(["Shift-Mod-k", "Shift-Mod-\\", "Mod-Alt-\\"]);

// ---------------------------------------------------------------------------
// Public API
// ---------------------------------------------------------------------------
// Creates an editor in parent. onChange(text) runs for the user's edits only,
// never for setText. Returns a small handle the notes pane drives.
// The editor holds text with "\n" line breaks only; notes.js puts each line's
// original break ("\r\n", "\r") back before saving, as the file preview does.
function createNoteEditor({ parent, text = "", label = "", onChange, slashLabel = (id) => id, renderBlock }) {
  const view = new EditorView({
    parent,
    state: EditorState.create({
      doc: text,
      extensions: [
        history(),
        indentUnit.of("  "),
        EditorState.tabSize.of(4),
        EditorView.lineWrapping,
        noteLanguage.extension,
        syntaxHighlighting(highlight),
        livePreview(renderBlock),
        slashMenu(slashLabel),
        linkClicks(),
        EditorView.inputHandler.of(taskShortcut),
        keymap.of([
          { key: "Enter", run: (v) => exitEmptyListItem(v) || insertNewlineContinueMarkup(v) },
          { key: "Backspace", run: deleteMarkupBackward },
          { key: "Tab", run: (v) => onListLine(v.state) && indentMore(v) },
          { key: "Shift-Tab", run: (v) => onListLine(v.state) && indentLess(v) },
          { key: "Mod-b", run: toggleWrap("**") },
          { key: "Mod-i", run: toggleWrap("*") },
          { key: "Mod-e", run: toggleWrap("`") },
          ...historyKeymap,
          ...defaultKeymap.filter((binding) => !APP_KEYS.has(binding.key)),
        ]),
        EditorView.contentAttributes.of({
          "aria-label": label, "aria-multiline": "true", spellcheck: "false", autocapitalize: "sentences",
          "data-1p-ignore": "", "data-lpignore": "true", "data-bwignore": "true", "data-form-type": "other",
        }),
        EditorView.perLineTextDirection.of(true),
        EditorView.focusChangeEffect.of((_, focusing) => setFocused.of(focusing)),
        EditorView.updateListener.of((update) => {
          if (update.docChanged && !update.transactions.some((tr) => tr.annotation(External))) {
            onChange?.(update.state.doc.toString());
          }
        }),
      ],
    }),
  });

  return {
    view,
    dom: view.dom,
    getText: () => view.state.doc.toString(),
    // Replaces the text with the smallest single change, so the caret and the
    // scroll position stay where they were. Not undoable and never reported as an edit.
    setText(next) {
      const current = view.state.doc.toString();
      if (next === current) return;
      let start = 0;
      const max = Math.min(current.length, next.length);
      while (start < max && current.charCodeAt(start) === next.charCodeAt(start)) start++;
      let endCur = current.length;
      let endNext = next.length;
      while (endCur > start && endNext > start && current.charCodeAt(endCur - 1) === next.charCodeAt(endNext - 1)) {
        endCur--;
        endNext--;
      }
      view.dispatch({
        changes: { from: start, to: endCur, insert: next.slice(start, endNext) },
        annotations: [External.of(true), Transaction.addToHistory.of(false)],
      });
    },
    setLabel(next) {
      view.contentDOM.setAttribute("aria-label", next);
    },
    focus: () => view.focus(),
    hasFocus: () => view.hasFocus,
    getSelection: () => ({ anchor: view.state.selection.main.anchor, head: view.state.selection.main.head }),
    select(anchor, head = anchor) {
      const len = view.state.doc.length;
      const clamp = (n) => Math.max(0, Math.min(len, n));
      view.dispatch({ selection: { anchor: clamp(anchor), head: clamp(head) }, scrollIntoView: true });
    },
    destroy: () => view.destroy(),
  };
}

export { createNoteEditor, safeHref, safeImageSrc };
