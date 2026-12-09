# CodeMirror bundle for the Notes editor

`static/vendor/codemirror/codemirror.min.js` is a prebuilt ESM bundle of the
CodeMirror 6 packages the Notes live editor (`static/app/note-editor.js`) uses.
The app has no build step; this directory only records how the vendored file
was made, so it can be rebuilt or upgraded on purpose.

```sh
cd contrib/vendor-codemirror
npm ci --ignore-scripts
npm run build
```

`entry.js` lists the exports. It imports the Markdown language object rather
than `markdown()`, which keeps the HTML, CSS and JavaScript language packages
out of the bundle (312 KB minified, about 104 KB gzipped). After an upgrade,
update the versions and the SHA-256 in `THIRD_PARTY_NOTICES.md`, the package
list in `static/vendor/codemirror/LICENSE`, and the `?v=` of the bundle in the
import map in `static/index.html`.
