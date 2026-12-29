/* Offline syntax highlighting shared by Markdown and the read-only file viewer. */
(() => {
  "use strict";

  const { escHtml } = window.TerraceDOM;
  const hljs = window.TerraceHLJS;
  const languages = new Map();
  for (const name of hljs?.listLanguages() || []) {
    languages.set(name, name);
    for (const alias of hljs.getLanguage(name).aliases || []) languages.set(alias, name);
  }
  for (const [name, aliases] of Object.entries({
    python: "pyi pyw", bash: "bashrc zshrc shellscript", xml: "htm",
    makefile: "gnumakefile", dockerfile: "containerfile", powershell: "psm1",
    c: "csrc chdr", cpp: "c++src c++hdr",
  })) {
    for (const alias of aliases.split(" ")) languages.set(alias, name);
  }

  function languageFor(name, mime = "") {
    const file = String(name || "").toLowerCase().split(/[\\/]/).pop();
    const ext = file.slice(file.lastIndexOf(".") + 1);
    const type = String(mime || "").toLowerCase().split(";")[0].trim();
    const subtype = type.split("/")[1]?.replace(/^x-/, "").replace(/^.+\+(json|xml)$/, "$1");
    return languages.get(ext) || languages.get(subtype) || "plaintext";
  }

  const encoder = new TextEncoder();
  function highlight(text, language, limit = 64 * 1024) {
    if (hljs && language !== "plaintext" && text.length <= limit && encoder.encode(text).length <= limit) {
      try {
        return hljs.highlight(text, { language, ignoreIllegals: true }).value;
      } catch {
        // A grammar failure must never prevent reading the original source.
      }
    }
    return escHtml(text);
  }

  // Only process escaped source or highlight.js output. Its tags are spans,
  // including nested scopes such as substitutions inside multiline strings.
  function splitLines(html) {
    const stack = [];
    return html.split("\n").map(line => {
      const prefix = stack.join("");
      for (const [tag] of line.matchAll(/<span class="[^"]*">|<\/span>/g)) {
        if (tag === "</span>") stack.pop();
        else stack.push(tag);
      }
      return prefix + line + "</span>".repeat(stack.length);
    });
  }

  function lineRange(anchor, count) {
    const match = /^#?L?([0-9]+)(?:-L?([0-9]+))?$/i.exec(anchor);
    if (!match) return null;
    const clamp = n => Math.min(count, Math.max(1, Number(n)));
    const a = clamp(match[1]), b = clamp(match[2] ?? match[1]);
    return { first: Math.min(a, b), last: Math.max(a, b) };
  }

  function renderFile(source, info) {
    const text = source.replace(/\r\n?/g, "\n");
    let count = 1;
    for (let i = 0; i < text.length; i++) if (text[i] === "\n") count++;
    const range = lineRange(info.line_anchor, count);
    const language = languageFor(info.name || info.path, info.mime_type);
    const large = count > 6000;
    const lines = large || source.length > 256 * 1024
      ? escHtml(text).split("\n")
      : splitLines(highlight(text, language, 256 * 1024));
    const rows = [];
    for (let start = 1; start <= count;) {
      const active = range && start >= range.first && start <= range.last;
      // Bound DOM size even when most of a large file consists of blank lines.
      // Start a separate group at each highlight boundary for exact scrolling.
      let end = large ? Math.min(start + 255, count) : start;
      // Chrome drops a final LF inside the last inline box when copying the entire file.
      if (start < count && end === count && lines[count - 1] === "") end--;
      if (range && start < range.first) end = Math.min(end, range.first - 1);
      if (active) end = Math.min(end, range.last);
      let numbers = String(start);
      for (let n = start + 1; n <= end; n++) numbers += "\n" + n;
      const body = lines.slice(start - 1, end).join("\n");
      rows.push(`<span class="code-line${active ? " is-target" : ""}" data-line="${numbers}">${body}</span>`);
      start = end + 1;
    }
    // Inline boxes let each literal separator contribute exactly one newline to selections and innerText.
    return `<pre class="doc-viewer code-viewer" style="--digits:${String(count).length}ch"><code>${rows.join("\n")}</code></pre>`;
  }

  window.TerraceCode = { languageFor, highlight, splitLines, lineRange, renderFile };
})();
