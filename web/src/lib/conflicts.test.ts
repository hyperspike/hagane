import { test } from "node:test";
import assert from "node:assert/strict";
import { conflicts, hasMarkers, resolve } from "./conflicts.ts";

const f = ["a", "<<<<<<< HEAD", "mine", "=======", "theirs", "theirs2", ">>>>>>> main", "b", "<<<<<<< HEAD", "x", "||||||| base", "o", "=======", "y", ">>>>>>> main", "c"].join("\n");

test("finds each conflict, dropping diff3's ancestor", () => {
  const cs = conflicts(f);
  assert.equal(cs.length, 2);
  assert.deepEqual([cs[0]!.start, cs[0]!.end, cs[0]!.head, cs[0]!.base, cs[0]!.headLabel, cs[0]!.baseLabel], [1, 6, ["mine"], ["theirs", "theirs2"], "HEAD", "main"]);
  assert.deepEqual([cs[1]!.head, cs[1]!.base], [["x"], ["y"]]);
});
test("resolves one at a time", () => {
  const once = resolve(f, 0, "base");
  assert.equal(conflicts(once).length, 1);
  assert.ok(once.startsWith("a\ntheirs\ntheirs2\nb\n"));
  const done = resolve(once, 0, "both");
  assert.equal(done, "a\ntheirs\ntheirs2\nb\nx\ny\nc");
  assert.equal(hasMarkers(done), false);
  assert.equal(resolve(f, 1, "head").endsWith("b\nx\nc"), true);
});
test("markers anywhere count; unterminated ones aren't conflicts", () => {
  assert.equal(hasMarkers("a\n=======\nb"), true);
  assert.equal(hasMarkers("a\n== x\nb"), false);
  assert.equal(conflicts("<<<<<<< a\nx\n=======\ny").length, 0);
});
