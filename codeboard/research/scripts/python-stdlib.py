#!/usr/bin/env python3
"""Rewrites internal/extract/python/stdlib.go, the standard library's
top-level module names the Python extractor uses for std:python: rule
patterns, from sys.stdlib_module_names of the Python running it (3.10 or
later). Run from the repository root after a new Python release, then
gofmt the file."""
import sys

names = sorted(sys.stdlib_module_names)
lines, cur = [], "\t"
for n in names:
    tok = '"%s": true, ' % n
    if len(cur) + len(tok) > 100:
        lines.append(cur.rstrip())
        cur = "\t"
    cur += tok
lines.append(cur.rstrip())
v = "%d.%d" % sys.version_info[:2]
with open("internal/extract/python/stdlib.go", "w") as f:
    f.write("""// Code generated from sys.stdlib_module_names of CPython %s; DO NOT EDIT.
// Regenerate with research/scripts/python-stdlib.py.

package python

// stdlib are the top-level modules of Python's standard library, for
// codegraph.AttrStdImports. A newer Python's additions are missed until
// the list is regenerated; that leaves a rule unchecked, never wrong.
var stdlib = map[string]bool{
%s
}
""" % (v, "\n".join(lines)))
