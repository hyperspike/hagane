#!/usr/bin/env python3
"""Measure how often documents and comments name code as an example.

docs/decisions/example-references.md asks whether references written as
examples ("keyed like `api/openapi.yaml::/components/schemas/User`") should
be told apart from references that point at what they describe. This
script counts, in one repository's tracked files:

  - Markdown code spans that resolve exactly to a node key or a file key
    (the linker's `extracted`, confidence-100 case for spans with a slash);
  - paths with a slash in code comments that name an existing file;

and classifies each by the text around it:

  cue     the line has an example cue ("e.g.", "for example", "such as",
          "for instance", "example", "like `");
  table   the span is in a Markdown table whose header row says "example";
  plain   neither.

Usage: example_spans.py REPO KEYS_FILE [--show cue|table|plain] [--limit N]

KEYS_FILE holds the graph's node keys, one per line, e.g. exported with
  SELECT key FROM code_nodes WHERE graph_id = '<graph id>';
It is an approximation of the linker: it does not model bare names, nearest
-candidate rules or fragments, only exact keys and file paths.
"""
import argparse
import os
import re
import subprocess
import sys
from collections import Counter

CUE = re.compile(r"\be\.g\.|\bfor example\b|\bfor instance\b|\bsuch as\b|\bexamples?\b|\blike `", re.I)
SPAN = re.compile(r"(?<!`)`([^`\n]+)`(?!`)")
COMMENT = re.compile(r"^\s*(//|#|--|\*|/\*)\s?(.*)$")
PATHISH = re.compile(r"(?<![\w./-])((?:\.{1,2}/)?[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)+)")
CODE_EXT = {".go", ".py", ".ts", ".js", ".vue", ".rs", ".sql", ".sh", ".yaml", ".yml", ".proto", ".java", ".c", ".h", ".tf"}


def tracked(repo):
    out = subprocess.run(["git", "-C", repo, "ls-files"], capture_output=True, text=True, check=True).stdout
    return [p for p in out.splitlines() if "testdata/" not in p and "fixtures/" not in p and "node_modules/" not in p]


def markdown(repo, rel, keys, files, hits):
    in_fence = False
    table_example = False
    with open(os.path.join(repo, rel), encoding="utf-8", errors="replace") as fh:
        lines = fh.read().splitlines()
    for i, line in enumerate(lines):
        if line.lstrip().startswith("```"):
            in_fence = not in_fence
            continue
        if in_fence:
            continue
        stripped = line.strip()
        if stripped.startswith("|"):
            # A header row is a table line followed by a |---| separator.
            if i + 1 < len(lines) and re.match(r"^\s*\|?\s*:?-{3,}", lines[i + 1]):
                table_example = "example" in stripped.lower()
        else:
            table_example = False
        for m in SPAN.finditer(line):
            s = m.group(1).strip().removesuffix("()")
            target = None
            if "/" in s:
                p = os.path.normpath(s.removeprefix("./"))
                if s in keys:
                    target = s
                elif p in files:
                    target = p
            if target is None:
                continue
            kind = "table" if table_example and stripped.startswith("|") else ("cue" if CUE.search(line) else "plain")
            hits.append(("markdown", kind, rel, i + 1, target, stripped))


def comments(repo, rel, files, hits):
    with open(os.path.join(repo, rel), encoding="utf-8", errors="replace") as fh:
        lines = fh.read().splitlines()
    for i, line in enumerate(lines):
        m = COMMENT.match(line)
        if not m:
            continue
        text = m.group(2)
        for pm in PATHISH.finditer(text):
            raw = pm.group(1).rstrip(".,;:)")
            base = raw.split("::")[0].split("#")[0]
            cand = os.path.normpath(os.path.join(os.path.dirname(rel), base)) if base.startswith(".") else base
            if cand not in files:
                continue
            hits.append(("comment", "cue" if CUE.search(text) else "plain", rel, i + 1, cand, line.strip()))


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("repo")
    ap.add_argument("keys")
    ap.add_argument("--show", choices=["cue", "table", "plain"])
    ap.add_argument("--limit", type=int, default=40)
    a = ap.parse_args()
    with open(a.keys, encoding="utf-8") as fh:
        keys = {k.strip() for k in fh if k.strip()}
    paths = tracked(a.repo)
    files = set(paths)
    hits = []
    for rel in paths:
        if rel.endswith(".md"):
            markdown(a.repo, rel, keys, files, hits)
        elif os.path.splitext(rel)[1] in CODE_EXT:
            comments(a.repo, rel, files, hits)
    counts = Counter((h[0], h[1]) for h in hits)
    for src in ("markdown", "comment"):
        total = sum(v for (s, _), v in counts.items() if s == src)
        parts = ", ".join(f"{k} {counts[(src, k)]}" for k in ("cue", "table", "plain") if counts[(src, k)])
        print(f"{src}: {total} references ({parts})")
    sym = Counter(h[1] for h in hits if h[0] == "markdown" and "::" in h[4])
    print(f"markdown spans naming a declaration key (with ::): {sum(sym.values())} ({dict(sym)})")
    if a.show:
        for h in [h for h in hits if h[1] == a.show][: a.limit]:
            print(f"{h[2]}:{h[3]}  {h[4]}\n    {h[5][:160]}")


if __name__ == "__main__":
    sys.exit(main())
