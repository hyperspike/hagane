import { test } from "node:test";
import assert from "node:assert/strict";
import { headLines, place, type LineAnnotation } from "./annotations.ts";

const patch = "@@ -1,3 +1,4 @@\n a\n-b\n+B\n+C\n c\n";
const a = (path: string, start: number, end = start) =>
  ({ id: start, path, start_line: start, end_line: end, annotation_level: "failure", title: "", message: "m", raw_details: "",
    check_run_id: "r", check_run_name: "lint" }) as LineAnnotation;

test("headLines: added and context lines, not removed ones", () => {
  assert.deepEqual([...headLines(patch)].sort(), [1, 2, 3, 4]);
  assert.equal(headLines(undefined).size, 0);
});

test("place: under the last shown line of the range; the rest elsewhere", () => {
  const files = [{ path: "x.go", patch }];
  const p = place([a("x.go", 2), a("x.go", 3, 9), a("x.go", 40), a("y.go", 1)], files, false);
  assert.deepEqual([...p.at.get("x.go")!.keys()].sort(), [2, 4]);
  assert.deepEqual(p.elsewhere.map((x) => x.start_line), [40]);
  // Once every file is loaded, one on a file the diff hasn't is elsewhere too.
  assert.deepEqual(place([a("y.go", 1)], files, true).elsewhere.map((x) => x.path), ["y.go"]);
});
