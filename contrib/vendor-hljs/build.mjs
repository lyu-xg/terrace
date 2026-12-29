import { build } from "esbuild";
import { copyFile } from "node:fs/promises";

// Run npm ci && npm run build here. No build tools are needed by Terrace.
const languages = [
  "python", "go", "javascript", "typescript", "bash", "shell", "json", "yaml",
  "ini", "sql", "rust", "c", "cpp", "csharp", "java", "swift", "kotlin", "xml",
  "css", "scss", "diff", "markdown", "makefile", "dockerfile", "nginx", "protobuf",
  "graphql", "lua", "ruby", "php", "r", "latex", "powershell", "plaintext",
];
const output = "../../static/vendor/hljs";
await build({
  stdin: {
    resolveDir: process.cwd(),
    contents: [
      'import hljs from "highlight.js/lib/core";',
      ...languages.map(name => `import ${name} from "highlight.js/lib/languages/${name}";`),
      ...languages.map(name => `hljs.registerLanguage("${name}", ${name});`),
      "window.TerraceHLJS = hljs;",
    ].join("\n"),
  },
  bundle: true,
  format: "iife",
  minify: true,
  target: "es2020",
  // Keep literal whitespace in grammar patterns escaped on a single line.
  supported: { "template-literal": false },
  legalComments: "none",
  outfile: output + "/highlight.min.js",
});
await copyFile("node_modules/highlight.js/LICENSE", output + "/LICENSE");
