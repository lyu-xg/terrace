// Run with node --experimental-vm-modules tools/frontend-graph.mjs [app directory]
import { readFileSync, readdirSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { SourceTextModule } from "node:vm";

const root = resolve(process.argv[2] ?? fileURLToPath(new URL("../static/app/", import.meta.url)));
const graph = new Map();
for (const name of readdirSync(root).filter(name => name.endsWith(".js")).sort()) {
  const file = join(root, name);
  const source = readFileSync(file, "utf8");
  // V8 includes re-exports and side-effect imports. Include literal dynamic
  // imports too, so the on-demand Notes editor participates in the graph.
  const module = new SourceTextModule(source, { identifier: file });
  const lazy = [...source.matchAll(/\bimport\s*\(\s*["']([^"']+)["']/g)].map(match => match[1]);
  const targets = [...module.dependencySpecifiers, ...lazy]
    .map(spec => resolve(dirname(file), spec))
    .filter(target => dirname(target) === root)
    .map(target => relative(root, target));
  graph.set(name, new Set(targets));
}

// Tarjan's algorithm. An edge to a node still on the stack can close a cycle.
const index = new Map();
const low = new Map();
const stack = [];
const active = new Set();
const components = [];
function visit(name) {
  if (!graph.has(name)) throw new Error(`Missing module ${name}`);
  index.set(name, index.size);
  low.set(name, index.get(name));
  stack.push(name);
  active.add(name);
  for (const target of graph.get(name)) {
    if (!index.has(target)) {
      visit(target);
      low.set(name, Math.min(low.get(name), low.get(target)));
    } else if (active.has(target)) {
      low.set(name, Math.min(low.get(name), index.get(target)));
    }
  }
  if (low.get(name) !== index.get(name)) return;
  const component = [];
  while (stack.length) {
    const member = stack.pop();
    active.delete(member);
    component.push(member);
    if (member === name) break;
  }
  components.push(component.sort());
}
for (const name of graph.keys()) if (!index.has(name)) visit(name);

const sizes = components.map(group => group.length).sort((a, b) => b - a);
console.log(`${graph.size} modules, SCC sizes [${sizes.join(", ")}]`);
for (const group of components) {
  if (group.length === 1 && !graph.get(group[0]).has(group[0])) continue;
  console.error(`Cyclic component (${group.length}): ${group.join(", ")}`);
  process.exitCode = 1;
}
