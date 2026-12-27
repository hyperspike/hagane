import assert from "node:assert/strict";
import { test } from "node:test";
import { formatMinutes, parseMinutes } from "./duration.ts";

test("durations read and written as time tracking does", () => {
  assert.equal(parseMinutes("1h 30m"), 90);
  assert.equal(parseMinutes("1d"), 480);
  assert.equal(parseMinutes("2"), 120);
  assert.equal(parseMinutes("-1h"), -60);
  assert.equal(parseMinutes("1y"), null);
  assert.equal(formatMinutes(2400 + 480 + 90), "1w 1d 1h 30m");
  assert.equal(formatMinutes(-60), "-1h");
});
