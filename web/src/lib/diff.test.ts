import { test } from "node:test";
import assert from "node:assert/strict";
import { parsePatch } from "./diff.ts";

test("parsePatch numbers old and new lines across hunks", () => {
  const rows = parsePatch(
    "@@ -1,3 +1,3 @@ func main() {\n a\n-b\n+B\n c\n@@ -10,2 +10,3 @@\n x\n+y\n z\n\\ No newline at end of file\n",
  );
  assert.deepEqual(rows, [
    { kind: "hunk", header: "@@ -1,3 +1,3 @@ func main() {", oldStart: 1, newStart: 1 },
    { kind: "context", oldLine: 1, newLine: 1, text: "a" },
    { kind: "del", oldLine: 2, text: "b" },
    { kind: "add", newLine: 2, text: "B" },
    { kind: "context", oldLine: 3, newLine: 3, text: "c" },
    { kind: "hunk", header: "@@ -10,2 +10,3 @@", oldStart: 10, newStart: 10 },
    { kind: "context", oldLine: 10, newLine: 10, text: "x" },
    { kind: "add", newLine: 11, text: "y" },
    { kind: "context", oldLine: 11, newLine: 12, text: "z" },
    { kind: "note", text: "No newline at end of file" },
  ]);
});

test("parsePatch handles a new file and single-line hunks", () => {
  assert.deepEqual(parsePatch("@@ -0,0 +1 @@\n+only\n"), [
    { kind: "hunk", header: "@@ -0,0 +1 @@", oldStart: 0, newStart: 1 },
    { kind: "add", newLine: 1, text: "only" },
  ]);
});

test("parsePatch of an empty patch is empty", () => {
  assert.deepEqual(parsePatch(""), []);
});
