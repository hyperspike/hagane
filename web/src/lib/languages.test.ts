import { test } from "node:test";
import assert from "node:assert/strict";
import { percent, slices } from "./languages.ts";

const l = (name: string, share: number) => ({ name, share, bytes: Math.round(share * 1000) });

test("the top languages, then Other", () => {
  const s = slices([l("Go", 0.7), l("TypeScript", 0.2), l("Shell", 0.06), l("Makefile", 0.04)], 2);
  assert.deepEqual(s.map((x) => x.name), ["Go", "TypeScript", "Other"]);
  assert.ok(Math.abs(s[2]!.percent - 10) < 1e-9);
  assert.equal(s[0]!.color, slices([l("Go", 1)])[0]!.color);
});

test("slivers go to Other, and no Other when nothing is left", () => {
  assert.deepEqual(slices([l("Go", 0.9995), l("Awk", 0.0005)]).map((x) => x.name), ["Go"]);
  assert.deepEqual(slices([]), []);
});

test("percent", () => {
  assert.equal(percent(66.666), "66.7%");
  assert.equal(percent(0.04), "<0.1%");
});
