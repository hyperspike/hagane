import assert from "node:assert/strict";
import { test } from "node:test";
import type { Issue } from "@/api/types";
import { allClosed, parseRef, pickerQuery, progress, RELATION_KINDS, relationText } from "./relations.ts";

test("parseRef: a number, #n, or owner/repo#n", () => {
  assert.deepEqual(parseRef("12"), { number: 12 });
  assert.deepEqual(parseRef(" #7 "), { number: 7 });
  assert.deepEqual(parseRef("acme/site#3"), { repository: "acme/site", number: 3 });
  assert.equal(parseRef("#0"), undefined);
  assert.equal(parseRef("fix the build"), undefined);
  assert.equal(parseRef("acme#3"), undefined);
});

test("progress rounds down, and none is nought", () => {
  assert.deepEqual(progress({ total: 3, completed: 2, percent_completed: 66 }), { text: "2 of 3", percent: 66 });
  assert.deepEqual(progress({ total: 0, completed: 0, percent_completed: 0 }), { text: "0 of 0", percent: 0 });
});

test("allClosed: open, with sub-issues, every one closed", () => {
  const i = (state: "open" | "closed", total: number, completed: number) =>
    ({ state, sub_issues_summary: { total, completed, percent_completed: 0 } }) as unknown as Issue;
  assert.equal(allClosed(i("open", 2, 2)), true);
  assert.equal(allClosed(i("open", 2, 1)), false);
  assert.equal(allClosed(i("open", 0, 0)), false);
  assert.equal(allClosed(i("closed", 2, 2)), false);
});

test("pickerQuery stays within the owner", () => {
  assert.equal(pickerQuery("acme", " schema "), "org:acme is:issue schema");
  assert.equal(pickerQuery("acme", ""), "org:acme is:issue is:open sort:updated");
});

test("every relation kind says something", () => {
  for (const k of RELATION_KINDS) assert.ok(!relationText(k).includes("_"));
});
