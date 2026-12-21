import { test } from "node:test";
import assert from "node:assert/strict";
import { bytes, dayLabel, groupBy, plural, relativeTime, shortSha } from "./format.ts";
import { linesOf, messageRest } from "./text.ts";

test("relativeTime", () => {
  const now = Date.parse("2026-12-21T12:00:00Z");
  assert.equal(relativeTime("2026-12-21T11:59:50Z", now), "just now");
  assert.equal(relativeTime("2026-12-21T11:55:00Z", now), "5 minutes ago");
  assert.equal(relativeTime("2026-12-21T10:00:00Z", now), "2 hours ago");
  assert.equal(relativeTime("2026-12-20T12:00:00Z", now), "yesterday");
  assert.equal(relativeTime("2026-11-15T12:00:00Z", now), "last month");
});

test("bytes", () => {
  assert.equal(bytes(0), "0 B");
  assert.equal(bytes(1023), "1023 B");
  assert.equal(bytes(1536), "1.5 KiB");
  assert.equal(bytes(14 * 1024 + 300), "14 KiB");
  assert.equal(bytes(6.8 * 1024 * 1024), "6.8 MiB");
});

test("plural and shortSha", () => {
  assert.equal(plural(1, "commit"), "1 commit");
  assert.equal(plural(1200, "commit"), "1,200 commits");
  assert.equal(plural(2, "branch", "branches"), "2 branches");
  assert.equal(shortSha("ab8e8ada01843ca30d1bfb2b284633481ceeb114"), "ab8e8ada01");
});

test("linesOf drops only the final newline", () => {
  assert.deepEqual(linesOf(""), []);
  assert.deepEqual(linesOf("a\nb\n"), ["a", "b"]);
  assert.deepEqual(linesOf("a\n\n"), ["a", ""]);
  assert.deepEqual(linesOf("a\r\nb"), ["a", "b"]);
});

test("messageRest drops the subject paragraph", () => {
  assert.equal(messageRest(undefined), "");
  assert.equal(messageRest("Print a widget"), "");
  assert.equal(messageRest("Print a widget\n\nSigned-off-by: Alice"), "Signed-off-by: Alice");
  assert.equal(messageRest("Two-line\nsubject\n\nBody one.\n\nBody two.\n"), "Body one.\n\nBody two.");
});

test("dayLabel and groupBy", () => {
  assert.equal(dayLabel("2026-12-20T23:30:00Z", "UTC"), "Dec 20, 2026");
  assert.equal(dayLabel("2026-12-20T23:30:00Z", "Asia/Tokyo"), "Dec 21, 2026");
  const g = groupBy(["a1", "a2", "b1", "a3"], (s) => s[0]!);
  assert.deepEqual(g.map((x) => [x.key, x.items.length]), [["a", 2], ["b", 1], ["a", 1]]);
});
