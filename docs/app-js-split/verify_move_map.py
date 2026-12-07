#!/usr/bin/env python3
"""Check that the static/app.js split is a pure line move.

Usage: python3 docs/app-js-split/verify_move_map.py [BASE_REV]   (default 7423047)

Every line of the old static/app.js must appear exactly once in move-map.tsv,
except the IIFE wrapper and the nine `let` declarations that became fields of
`shared` in static/app/state.js. Mapped lines must be byte-identical, apart from
rows marked "converted", where the only change is NAME -> shared.NAME. Every
line of the new files that no row maps must be generated glue: an import or
export statement, a blank line, the `shared` object or the entry header.
"""

from __future__ import annotations

import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SHARED = [
    "focusedPaneName", "projectPageOpenSeq", "projectPageOpenPending", "projectPageReturnFocus",
    "diffTargetThreadId", "diffReturnFocus", "projectModalColor", "resetModalState", "ppPinEdited",
]
GLUE = re.compile(
    r"^(?:$|import .*|import \{|export \{|\};?|  \};|\} from \"\./[\w-]+\.js\";|  [\w$, ]+,?"
    r"|  // .*|  const shared = \{|    \w+: .*,|// Entry module\. .*)$"
)


def main() -> int:
    base = sys.argv[1] if len(sys.argv) > 1 else "7423047"
    old = subprocess.run(
        ["git", "-C", str(ROOT), "show", f"{base}:static/app.js"],
        check=True, capture_output=True, text=True,
    ).stdout.split("\n")[:-1]
    files: dict[str, list[str]] = {}
    covered = [0] * (len(old) + 1)
    mapped: dict[str, set[int]] = {}
    errors = []
    for row in (ROOT / "docs/app-js-split/move-map.tsv").read_text().splitlines()[2:]:
        o1, o2, path, n1, n2, *note = row.split("\t")
        o1, o2, n1, n2 = int(o1), int(o2), int(n1), int(n2)
        if o2 - o1 != n2 - n1:
            errors.append(f"length mismatch: {row}")
            continue
        new = files.setdefault(path, (ROOT / path).read_text().split("\n")[:-1])
        for k in range(o2 - o1 + 1):
            covered[o1 + k] += 1
            mapped.setdefault(path, set()).add(n1 + k)
            got = new[n1 + k - 1]
            if note and note[0] == "converted":
                got = re.sub(r"\bshared\.(" + "|".join(SHARED) + r")\b", r"\1", got)
            if got != old[o1 + k - 1]:
                errors.append(f"{path}:{n1 + k} differs from old line {o1 + k}")
    unmapped_old = {
        i for i in range(1, len(old) + 1) if covered[i] == 0
    }
    expected_unmapped = {1, 2, 3, 4, len(old)} | {
        i + 1 for i, line in enumerate(old) if re.fullmatch(r"  let (" + "|".join(SHARED) + r") = .*;", line)
    }
    if unmapped_old != expected_unmapped:
        errors.append(f"unexpected unmapped old lines: {sorted(unmapped_old ^ expected_unmapped)[:20]}")
    if any(c > 1 for c in covered):
        errors.append("some old lines are mapped twice")
    for path in sorted({"static/app.js", *(f"static/app/{p.name}" for p in (ROOT / "static/app").glob("*.js"))}):
        new = files.get(path) or (ROOT / path).read_text().split("\n")[:-1]
        for i, line in enumerate(new, 1):
            if i not in mapped.get(path, set()) and not (path == "static/app.js" and i == 1) and not GLUE.match(line):
                errors.append(f"{path}:{i} is neither mapped nor glue: {line[:80]}")
    for e in errors[:50]:
        print(e)
    print(f"old lines: {len(old)}, mapped: {sum(covered)}, errors: {len(errors)}")
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(main())
