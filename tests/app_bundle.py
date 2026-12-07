"""Rebuild the ES-module frontend as one classic script for the Node VM tests.

The browser loads static/app.js as a module, and it imports static/app/*.js. The
Node tests run the frontend with vm.runInNewContext, which cannot load modules,
so they get one IIFE instead. The IIFE holds every module body in the order the
browser evaluates the modules, with the import and export statements removed.
All top-level names then share one scope, as they do across the module graph.
"""

from __future__ import annotations

import re
import tempfile
from pathlib import Path

STATIC_ROOT = Path(__file__).resolve().parent.parent / "static"

_IMPORT_RE = re.compile(r'^import\s+(?:\{[^}]*\}\s+from\s+)?"(\./[^"]+\.js)";\n', re.M)
_EXPORT_RE = re.compile(r"^export\s+\{[^}]*\};\n", re.M)


def app_module_order(static_root: Path = STATIC_ROOT) -> list[Path]:
    """Return app.js and its imported modules in ES module evaluation order."""
    order: list[Path] = []
    seen: set[Path] = set()

    def visit(path: Path) -> None:
        if path in seen:
            return
        seen.add(path)
        for spec in _IMPORT_RE.findall(path.read_text(encoding="utf-8")):
            visit((path.parent / spec).resolve())
        order.append(path)

    visit((static_root / "app.js").resolve())
    return order


def app_bundle_source(static_root: Path = STATIC_ROOT) -> str:
    modules = app_module_order(static_root)
    entry = modules[-1]
    head = entry.read_text(encoding="utf-8").split("\n", 1)[0]
    parts = [head, "", "(() => {", '  "use strict";']
    for path in modules:
        text = _EXPORT_RE.sub("", _IMPORT_RE.sub("", path.read_text(encoding="utf-8")))
        if path == entry:
            text = text.split("\n", 1)[1]
        parts.append(text.strip("\n"))
    parts.append("})();")
    return "\n".join(parts) + "\n"


_bundle_dir: tempfile.TemporaryDirectory[str] | None = None


def app_bundle_path() -> Path:
    """Write the bundle to a temporary app.js and return its path."""
    global _bundle_dir
    if _bundle_dir is None:
        _bundle_dir = tempfile.TemporaryDirectory(prefix="terrace-app-bundle-")
    path = Path(_bundle_dir.name) / "app.js"
    path.write_text(app_bundle_source(), encoding="utf-8")
    return path
