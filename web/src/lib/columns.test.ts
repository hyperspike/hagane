import { test } from "node:test";
import assert from "node:assert/strict";
import type { IssueFieldOption } from "@/api/types";
import {
  NONE,
  applyEdit,
  boardFieldOf,
  columnKey,
  countLabel,
  fullReason,
  hardOf,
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

test("a hard limit: kept, and taken off when the limit is", () => {
  let l = withLimit([], "a", 3, true);
  assert.deepEqual(l, [{ option_id: "a", limit: 3, hard: true }]);
  assert.ok(hardOf(l, "a"));
  l = withLimit(l, "a", 3);
  assert.deepEqual(l, [{ option_id: "a", limit: 3 }]);
  assert.equal(hardOf(l, "a"), false);
  assert.equal(hardOf(l, "b"), false);
  assert.deepEqual(withLimit(withLimit([], "a", 3, true), "a", null), []);
});

test("a hard limit is full at it, and says why", () => {
  assert.equal(fullReason("Doing", 2, 3, true), undefined);
  assert.match(fullReason("Doing", 3, 3, true)!, /Doing is full: its limit of 3 is hard/);
  assert.ok(fullReason("Doing", 5, 3, true));
  assert.equal(fullReason("Doing", 5, 3, false), undefined);
  assert.equal(fullReason("Doing", 5, undefined, true), undefined);
  const c = countLabel(3, 3, true);
  assert.ok(c.full);
  assert.equal(c.over, false);
  assert.match(c.label, /hard limit 3, full/);
  assert.equal(countLabel(3, 3).full, false);
  assert.equal(countLabel(2, 3, true).full, false);
});

test("a count against its limit warns past it", () => {
  assert.deepEqual(countLabel(3, undefined), { text: "3", over: false, full: false, label: "3 items" });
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

test("an edit made again on a list read afresh, when it still fits", () => {
  // Meanwhile another added Blocked and renamed Done to Shipped.
  const fresh = [opt("a", "Todo"), opt("b", "In progress"), opt("c", "Shipped"), opt("d", "Blocked")];
  const renamed = applyEdit(fresh, { kind: "change", id: "b", name: "Doing", color: "yellow", description: "" })!;
  assert.deepEqual(renamed.map((o) => o.name), ["Todo", "Doing", "Shipped", "Blocked"]);
  assert.deepEqual(ids(applyEdit(fresh, { kind: "shift", id: "a", by: 1 })!), ["b", "a", "c", "d"]);
  assert.deepEqual(ids(applyEdit(fresh, { kind: "move", id: "d", to: "b" })!), ["a", "d", "b", "c"]);
  assert.deepEqual(ids(applyEdit(fresh, { kind: "remove", id: "a" })!), ["b", "c", "d"]);
  assert.deepEqual(ids(applyEdit(fresh, { kind: "add", name: "Review", color: "blue" })!), ["a", "b", "c", "d", undefined]);
  // Others' changes are kept: nothing of Blocked or Shipped is undone.
  assert.ok(renamed.some((o) => o.id === "d") && renamed.some((o) => o.name === "Shipped"));
});

test("an edit that no longer fits is dropped, not forced", () => {
  const fresh = [opt("a", "Todo"), opt("c", "Done")]; // b was deleted
  assert.equal(applyEdit(fresh, { kind: "change", id: "b", name: "Doing", color: "gray", description: "" }), null);
  assert.equal(applyEdit(fresh, { kind: "remove", id: "b" }), null);
  assert.equal(applyEdit(fresh, { kind: "move", id: "a", to: "b" }), null);
  assert.equal(applyEdit(fresh, { kind: "add", name: "done", color: "gray" }), null);
  assert.equal(applyEdit(fresh, { kind: "change", id: "a", name: "Done", color: "gray", description: "" }), null);
});

test("the board falls back to Status, case aside", () => {
  const f = (id: string, name: string) => ({ id, name, data_type: "single_select", options: [], position: 0, created_at: "", updated_at: "" }) as never;
  assert.equal(boardFieldOf([f("x", "Area"), f("y", "status")], undefined)?.id, "y");
});
