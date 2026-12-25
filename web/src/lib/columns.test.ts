import { test } from "node:test";
import assert from "node:assert/strict";
import type { IssueFieldOption } from "@/api/types";
import {
  NONE,
  columnKey,
  countLabel,
  hiddenLanes,
  inputsOf,
  limitOf,
  nameTaken,
  optionAt,
  reordered,
  shownLanes,
  withChange,
  withHidden,
  withLimit,
  withOption,
  withoutOption,
} from "./columns.ts";

const opt = (id: string, name: string): IssueFieldOption => ({ id, name, color: "gray", description: "" });
const opts = [opt("a", "Todo"), opt("b", "In progress"), opt("c", "Done")];
const ids = (l: { id?: string }[]) => l.map((o) => o.id);
const lanes = [{ value: null }, { value: "a" }, { value: "b" }, { value: "c" }];

test("every kept option goes back with its id", () => {
  assert.deepEqual(ids(inputsOf(opts)), ["a", "b", "c"]);
  const added = withOption(opts, { name: " Blocked ", color: "red" });
  assert.deepEqual(ids(added), ["a", "b", "c", undefined]);
  assert.equal(added[3]!.name, "Blocked");
});

test("a rename keeps the id, so its values stay", () => {
  const r = withChange(opts, "b", { name: " Doing " });
  assert.deepEqual(ids(r), ["a", "b", "c"]);
  assert.equal(r[1]!.name, "Doing");
  assert.equal(withChange(opts, "a", { color: "green" })[0]!.color, "green");
  assert.equal(withChange(opts, "a", { description: "Not started" })[0]!.name, "Todo");
});

test("a delete leaves out that one only", () => {
  assert.deepEqual(ids(withoutOption(opts, "b")), ["a", "c"]);
});

test("reordering is the options' order, clamped", () => {
  assert.deepEqual(ids(reordered(opts, 0, 2)), ["b", "c", "a"]);
  assert.deepEqual(ids(reordered(opts, 2, 0)), ["c", "a", "b"]);
  assert.deepEqual(ids(reordered(opts, 1, 9)), ["a", "c", "b"]);
  assert.deepEqual(ids(reordered(opts, 5, 0)), ["a", "b", "c"]);
});

test("names clash case aside, but not with themselves", () => {
  assert.ok(nameTaken(opts, "done"));
  assert.ok(!nameTaken(opts, "Done", "c"));
  assert.ok(!nameTaken(opts, "Blocked"));
});

test("a column's option index, past hidden ones", () => {
  // Shown: No Status, Todo, Done (In progress hidden).
  const shown = [{ value: null }, { value: "a" }, { value: "c" }];
  assert.equal(optionAt(opts, shown, 1), 0);
  assert.equal(optionAt(opts, shown, 2), 2);
  assert.equal(optionAt(opts, shown, 3), 3);
});

test("limits: set, replaced, taken off", () => {
  let l = withLimit([], "a", 3);
  assert.equal(limitOf(l, "a"), 3);
  l = withLimit(l, "a", 5);
  assert.deepEqual(l, [{ option_id: "a", limit: 5 }]);
  l = withLimit(l, NONE, 2);
  assert.equal(limitOf(l, NONE), 2);
  assert.deepEqual(withLimit(l, "a", null), [{ option_id: NONE, limit: 2 }]);
  assert.deepEqual(withLimit(l, "a", 0), [{ option_id: NONE, limit: 2 }]);
  assert.deepEqual(withLimit([], "a", 1.5), []);
});

test("a count against its limit warns past it", () => {
  assert.deepEqual(countLabel(3, undefined), { text: "3", over: false, label: "3 items" });
  assert.equal(countLabel(4, 4).over, false);
  const o = countLabel(5, 4);
  assert.equal(o.text, "5 / 4");
  assert.ok(o.over);
  assert.match(o.label, /over the limit/);
});

test("hidden columns, none among them", () => {
  assert.equal(columnKey({ value: null }), NONE);
  let h = withHidden([], NONE, true);
  h = withHidden(h, "b", true);
  h = withHidden(h, "b", true);
  assert.deepEqual(h, [NONE, "b"]);
  assert.deepEqual(shownLanes(lanes, h).map(columnKey), ["a", "c"]);
  assert.deepEqual(hiddenLanes(lanes, h).map(columnKey), [NONE, "b"]);
  assert.deepEqual(withHidden(h, NONE, false), ["b"]);
});
